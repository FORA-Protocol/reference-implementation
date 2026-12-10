// Package main implements fora-ledger: it reads what the Exchange, the Broker
// and the edge recorded about one executed transaction and renders the
// evidence chain that internal/evidencechain builds from those three views, on
// the terminal or as an HTML report. With -listen it serves the public evidence
// page instead: a form that takes a transaction id and shows the reduced chain.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/evidencechain"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
)

// defaultListenAddr is where the health probe looks when FORA_LEDGER_ADDR is
// unset. The CLI mode has no listener and never runs the probe.
const defaultListenAddr = ":8086"

func main() {
	runhttp.MaybeHealthcheck("FORA_LEDGER_ADDR", defaultListenAddr)
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "fora-ledger: %v\n", err)
		os.Exit(1)
	}
}

// Config is everything the three legs need. Endpoints and credentials come from
// flags and the environment only — nothing about a deployment is compiled in,
// so this binary carries no host, account or profile belonging to anyone.
type Config struct {
	// Listen is the serve mode's address; empty runs the CLI once.
	Listen        string
	TransactionID string
	AdminURL      string
	BrokerDBURL   string
	BrokerWindow  time.Duration
	EdgeLogGroups []string
	EdgeRegions   []string
	EdgeSkew      time.Duration
	Timeout       time.Duration
	AWS           AWSRunner
	Output        Output
}

// defaultEdgeRegions are the regions swept for a delivery record when the
// operator names none. Lambda@Edge logs land in the region that served the
// request: the regions of CloudFront's regional edge caches, which are the
// first thirteen here, and eu-north-1, which an earlier list carried. A
// download served from London, for example, is logged in eu-west-2. A region
// AWS adds later needs the flag. The tool says so when it finds nothing rather
// than reporting the delivery as missing.
var defaultEdgeRegions = []string{
	"us-east-1", "us-east-2", "us-west-1", "us-west-2",
	"eu-west-1", "eu-west-2", "eu-central-1",
	"ap-south-1", "ap-northeast-1", "ap-northeast-2", "ap-southeast-1", "ap-southeast-2",
	"sa-east-1", "eu-north-1",
}

func run(args []string, stdout io.Writer) error {
	cfg, err := parseConfig(args)
	if err != nil {
		return err
	}
	if cfg.Listen != "" {
		serve(cfg)
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()

	broker, pool := openBrokerLeg(ctx, cfg, nil)
	if pool != nil {
		defer pool.Close()
	}
	sources, err := Gather(ctx, cfg, broker, newEdgeLeg(cfg, nil))
	if err != nil {
		return err
	}
	return emit(ctx, stdout, cfg.Output, evidencechain.BuildLedger(sources))
}

func parseConfig(args []string) (Config, error) {
	fs := flag.NewFlagSet("fora-ledger", flag.ContinueOnError)
	fs.Usage = func() {
		// A failure to write usage text to the already-failing output stream
		// leaves nothing useful to do, so the error is discarded deliberately.
		_, _ = fmt.Fprint(fs.Output(), usage)
		fs.PrintDefaults()
	}
	listen := fs.String("listen", os.Getenv("FORA_LEDGER_ADDR"),
		"serve the public evidence page on this address, e.g. :8086, instead of rendering one transaction")
	tx := fs.String("tx", os.Getenv("TX"), "transaction id to render (required unless -listen)")
	adminURL := fs.String("admin-url", os.Getenv("FORA_ADMIN_URL"),
		// 8082 is the Exchange's ADMIN_ADDR default, so a tunnel that forwards
		// the admin port unchanged lands here. An operator reads this line while
		// the demo is running; a port that matches nothing costs them the time
		// it takes to go and look it up.
		"Exchange admin base URL, typically a local tunnel, e.g. http://127.0.0.1:8082")
	brokerDB := fs.String("broker-db", os.Getenv("BROKER_DB_URL"),
		"Broker Postgres DSN, typically through a tunnel; omit to skip the routing leg")
	logGroups := fs.String("edge-log-group", os.Getenv("FORA_EDGE_LOG_GROUP"),
		"comma-separated CloudWatch log groups of the edge functions, one per site; omit to skip the delivery leg")
	regions := fs.String("edge-regions", os.Getenv("FORA_EDGE_REGIONS"),
		"comma-separated regions to sweep for the delivery record")
	window := fs.Duration("broker-window", time.Hour,
		"how far before the transaction to look for the Broker's routing decision")
	skew := fs.Duration("edge-skew", 5*time.Minute,
		"clock-skew margin applied before the transaction when searching edge logs")
	timeout := fs.Duration("timeout", 2*time.Minute, "overall deadline for the whole run, or for one page with -listen")
	format := fs.String("format", formatText, "output format: text (to stdout) or html (to a file)")
	output := fs.String("output", "",
		"html only: where to write the report; defaults to ledger-<tx>-<UTC stamp>.html in the current directory")
	open := fs.Bool("open", true, "html only: open the saved report in the default browser")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}

	cfg := Config{
		Listen: *listen, TransactionID: *tx, AdminURL: *adminURL,
		BrokerDBURL: *brokerDB, BrokerWindow: *window,
		EdgeLogGroups: splitList(*logGroups), EdgeRegions: splitRegions(*regions), EdgeSkew: *skew,
		Timeout: *timeout, AWS: &SDKRunner{},
		Output: Output{
			Format: *format, Path: *output, Open: *open,
			openBrowser: openBrowser, now: clock.System{}.Now,
		},
	}
	return cfg, validate(cfg)
}

// validate refuses only what makes the run impossible. A missing Broker DSN or
// edge log group is a narrower chain, not an error: the operator may not have a
// tunnel open, and the rendered gap says which leg is missing and why.
func validate(cfg Config) error {
	if cfg.Listen != "" {
		return validateServe(cfg)
	}
	var missing []string
	if cfg.TransactionID == "" {
		missing = append(missing, "-tx / TX")
	}
	if cfg.AdminURL == "" {
		missing = append(missing, "-admin-url / FORA_ADMIN_URL")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required settings: %s", strings.Join(missing, ", "))
	}
	switch cfg.Output.Format {
	case formatText:
		if cfg.Output.Path != "" {
			return errors.New("-output applies to -format html only")
		}
	case formatHTML:
	default:
		return fmt.Errorf("-format must be %s or %s, got %q", formatText, formatHTML, cfg.Output.Format)
	}
	return nil
}

// validateServe refuses every setting the page would silently ignore. The
// transaction id comes from each visitor and the page is always HTML on the
// response.
func validateServe(cfg Config) error {
	if cfg.AdminURL == "" {
		return errors.New("missing required settings: -admin-url / FORA_ADMIN_URL")
	}
	var refused []string
	if cfg.TransactionID != "" {
		refused = append(refused, "-tx / TX")
	}
	if cfg.Output.Format != formatText {
		refused = append(refused, "-format")
	}
	if cfg.Output.Path != "" {
		refused = append(refused, "-output")
	}
	if !cfg.Output.Open {
		refused = append(refused, "-open")
	}
	if len(refused) > 0 {
		return fmt.Errorf("-listen serves the page and does not take: %s", strings.Join(refused, ", "))
	}
	return nil
}

func splitRegions(raw string) []string {
	if out := splitList(raw); len(out) > 0 {
		return out
	}
	return defaultEdgeRegions
}

// splitList reads a comma-separated flag value into its non-empty entries.
func splitList(raw string) []string {
	var out []string
	for _, v := range strings.Split(raw, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

const usage = `fora-ledger renders the cryptographic evidence chain for one executed
FORA transaction, joining three independent records of it:

  the Exchange   the signed offer, the agent's acceptance, and both proofs
  the Broker     its own audit of having offered that offer to that agent
  the edge       the delivery it authorized, joined on the signed URL's digest

Both Ed25519 signatures are re-verified offline, from the stored bytes and the
stored keys, with no live service involved.

The Exchange admin plane and the Broker database are reachable from inside a
deployment only, so both are normally addressed through a tunnel. The edge leg
reads CloudWatch Logs with the AWS SDK's default credentials: a profile or SSO
session on a workstation, the instance role inside the deployment.

  fora-ledger -tx <transaction-id>
  fora-ledger -tx <transaction-id> -format html [-output report.html] [-open=false]
  fora-ledger -listen :8086 -admin-url <url> [-broker-db <dsn>] [-edge-log-group <groups>]

Text goes to stdout. HTML is written to a self-contained file, its absolute
path is printed, and the default browser is opened on it unless -open=false.

With -listen the tool serves the public evidence page: a visitor pastes a
transaction id and reads the same chain as the HTML report. Without a log
group the page states that the edge leg is not read.
"fora-ledger healthcheck" probes that server's /healthz.

`
