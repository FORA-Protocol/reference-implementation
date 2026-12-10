// Structural guard: console.css answers every Bootstrap blue the console's
// markup can reach.
//
// The console's stylesheet, console.css, lays the FORA palette over Bootstrap
// 5.3.3 (bootstrap.min.css). Bootstrap reads some colours from variables the
// console redefines, but it also writes its blue straight into component
// variables, such as the fill of a pressed .btn-primary, and into a few rules,
// such as the fill of a ticked checkbox. A blue left there shows in one state
// only -- a pressed button, a focused link, a ticked box -- so no page test sees
// it. This guard reads both stylesheets and the markup that uses them:
//   - console.css itself names no Bootstrap blue;
//   - every Bootstrap rule that gives a property a Bootstrap blue, on a
//     selector the console's markup can match, is answered in console.css by a
//     rule on the same selector that gives the same property another value.
//
// A selector can match when every class it requires appears in a template's
// class attribute or in a string of one of the console's own scripts; a class
// inside :not() is not required. A theme attribute selector ([data-bs-theme])
// can match only if the markup names that attribute.
//
// It does not see:
//   - a class whose name is completed only when a page is drawn, such as
//     text-bg-{{.Status.Tone}} in the transaction templates or the wizard's
//     :class="'probe-' + c.outcome": only the fixed part of the name, text-bg-
//     or probe-, reaches the vocabulary;
//   - where an answer applies: an answer inside @media counts at every width;
//   - a colour console.css writes in a form other than a hex, a comma-separated
//     rgb() or rgba(), or a custom property's bare red, green and blue -- such
//     as hsl(), rgb() with spaces between its numbers, or a colour's name;
//   - a rule inside an at-rule other than @media and @supports.
//
// A colour is a Bootstrap blue when its hue lies between 212 and 220 degrees
// and its saturation is at least 0.4. Every blue in bootstrap.min.css sits
// between 215 and 217 degrees; the FORA blues sit at 228 and 229.
//
// The guard also holds the stylesheet's two promises about its fonts: every
// url() in it is a data: URI or a file the console serves, so nothing is
// fetched from another host, and every @font-face file sits beside an
// OFL.txt, the licence the font ships with.
package guards

import (
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// consoleWeb is the console's browser surface: templates/ and static/.
const consoleWeb = "src/console/internal/web"

func TestConsoleShowsNoBootstrapBlue(t *testing.T) {
	t.Parallel()
	web := filepath.Join(repoRoot(t), consoleWeb)
	bootstrap := parseStylesheet(readText(t, filepath.Join(web, "static", "bootstrap.min.css")))
	theme := parseStylesheet(readText(t, filepath.Join(web, "static", "console.css")))
	if len(bootstrap) == 0 || len(theme) == 0 {
		t.Fatal("a stylesheet parsed to no rules, so there is nothing to compare")
	}
	for _, r := range theme {
		for prop, value := range r.decls {
			if blues := bootstrapBlues(prop, value); len(blues) > 0 {
				t.Errorf("console.css gives %s %s a Bootstrap blue: %v", strings.Join(r.selectors, ", "), prop, blues)
			}
		}
	}
	vocabulary := markupVocabulary(t, web)
	answers := declarationsBySelector(theme)
	checked := 0
	for _, r := range bootstrap {
		for _, sel := range r.selectors {
			if !selectorReachable(sel, vocabulary) {
				continue
			}
			for prop, value := range r.decls {
				if len(bootstrapBlues(prop, value)) == 0 {
					continue
				}
				checked++
				if _, ok := answers[sel][prop]; !ok {
					t.Errorf("Bootstrap gives %s %s a Bootstrap blue (%s) and console.css does not answer it",
						sel, prop, value)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no reachable Bootstrap blue was found, so the guard checked nothing: is the vocabulary empty?")
	}
}

func TestConsoleStylesheetFetchesNothingFromAnotherHost(t *testing.T) {
	t.Parallel()
	web := filepath.Join(repoRoot(t), consoleWeb)
	css := readText(t, filepath.Join(web, "static", "console.css"))
	urls := reCSSURL.FindAllStringSubmatch(css, -1)
	if len(urls) == 0 {
		t.Fatal("console.css has no url(), so the guard checked nothing")
	}
	for _, m := range urls {
		target := strings.Trim(strings.TrimSpace(m[1]), `"'`)
		if strings.HasPrefix(target, "data:") {
			continue
		}
		target = strings.TrimPrefix(target, "/static/")
		if strings.Contains(target, ":") || strings.HasPrefix(target, "/") {
			t.Errorf("console.css loads %q from another host", target)
			continue
		}
		file := filepath.Join(web, "static", filepath.FromSlash(path.Clean(target)))
		if _, err := os.Stat(file); err != nil {
			t.Errorf("console.css loads %q, which the console does not serve: %v", target, err)
		}
	}
	faces := reFontFace.FindAllStringSubmatch(css, -1)
	if len(faces) == 0 {
		t.Fatal("console.css declares no @font-face, so the guard checked nothing")
	}
	for _, face := range faces {
		for _, m := range reCSSURL.FindAllStringSubmatch(face[0], -1) {
			dir := path.Dir(strings.TrimPrefix(strings.Trim(strings.TrimSpace(m[1]), `"'`), "/static/"))
			if _, err := os.Stat(filepath.Join(web, "static", filepath.FromSlash(dir), "OFL.txt")); err != nil {
				t.Errorf("the font %s is served without its licence beside it: %v", m[1], err)
			}
		}
	}
}

var (
	reCSSURL   = regexp.MustCompile(`url\(([^)]*)\)`)
	reFontFace = regexp.MustCompile(`@font-face\s*\{[^}]*\}`)
)

// cssRule is one style rule: its selectors, each on its own, and its
// declarations, the last of each property winning as in the browser.
type cssRule struct {
	selectors []string
	decls     map[string]string
}

var reComment = regexp.MustCompile(`(?s)/\*.*?\*/`)

// parseStylesheet reads every style rule of a stylesheet, descending into
// @media and @supports blocks. Other at-rules (@font-face, @keyframes,
// @charset) hold no selectors and are skipped.
func parseStylesheet(src string) []cssRule {
	var rules []cssRule
	src = reComment.ReplaceAllString(src, "")
	for len(src) > 0 {
		open := topLevelIndex(src, '{')
		if open < 0 {
			break
		}
		prelude := src[:open]
		if i := strings.LastIndex(prelude, ";"); i >= 0 {
			prelude = prelude[i+1:] // a statement such as @charset ends before the rule
		}
		prelude = strings.TrimSpace(prelude)
		end := closingBrace(src, open)
		body := src[open+1 : end]
		src = src[end+1:]
		switch {
		case strings.HasPrefix(prelude, "@media"), strings.HasPrefix(prelude, "@supports"):
			rules = append(rules, parseStylesheet(body)...)
		case strings.HasPrefix(prelude, "@"):
		default:
			rules = append(rules, cssRule{selectors: splitSelectors(prelude), decls: parseDeclarations(body)})
		}
	}
	return rules
}

// topLevelIndex is the index of the first c outside quotes and parentheses.
func topLevelIndex(s string, c byte) int {
	depth, quote := 0, byte(0)
	for i := 0; i < len(s); i++ {
		switch ch := s[i]; {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '"' || ch == '\'':
			quote = ch
		case ch == '(':
			depth++
		case ch == ')':
			depth--
		case ch == c && depth == 0:
			return i
		}
	}
	return -1
}

// closingBrace is the index of the brace that closes the one at open.
func closingBrace(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(s) - 1
}

// splitTopLevel splits s at sep, ignoring separators inside quotes and
// parentheses.
func splitTopLevel(s string, sep byte) []string {
	var parts []string
	for {
		i := topLevelIndex(s, sep)
		if i < 0 {
			return append(parts, s)
		}
		parts = append(parts, s[:i])
		s = s[i+1:]
	}
}

var reCombinator = regexp.MustCompile(`\s*([>+~])\s*`)

// splitSelectors splits a selector list, writing each selector one way:
// single spaces, and none around a combinator.
func splitSelectors(prelude string) []string {
	var out []string
	for _, s := range splitTopLevel(prelude, ',') {
		s = strings.Join(strings.Fields(s), " ")
		if s = reCombinator.ReplaceAllString(s, "$1"); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// parseDeclarations reads a rule's declarations; !important is dropped.
func parseDeclarations(body string) map[string]string {
	decls := map[string]string{}
	for _, d := range splitTopLevel(body, ';') {
		prop, value, ok := strings.Cut(d, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "!important"))
		decls[strings.ToLower(strings.TrimSpace(prop))] = value
	}
	return decls
}

// declarationsBySelector indexes a stylesheet's declarations by each of its
// selectors, so a rule written for several selectors answers for each.
func declarationsBySelector(rules []cssRule) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, r := range rules {
		for _, sel := range r.selectors {
			if out[sel] == nil {
				out[sel] = map[string]string{}
			}
			for prop, value := range r.decls {
				out[sel][prop] = value
			}
		}
	}
	return out
}

var (
	reHex     = regexp.MustCompile(`(?:#|%23)([0-9a-fA-F]{8}|[0-9a-fA-F]{6}|[0-9a-fA-F]{3,4})\b`)
	reRGB     = regexp.MustCompile(`(?i)rgba?\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})`)
	reTriplet = regexp.MustCompile(`^\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})\s*$`)
)

// bootstrapBlues is every colour in a declaration's value that is a Bootstrap
// blue: hex (also percent-encoded, as in an inline SVG), rgb() and rgba(), and
// the bare "r, g, b" triplet of a --*-rgb variable.
func bootstrapBlues(prop, value string) []string {
	var found []string
	for _, m := range reHex.FindAllStringSubmatch(value, -1) {
		if r, g, b, ok := hexColour(m[1]); ok && isBootstrapBlue(r, g, b) {
			found = append(found, m[0])
		}
	}
	matches := reRGB.FindAllStringSubmatch(value, -1)
	if strings.HasPrefix(prop, "--") {
		matches = append(matches, reTriplet.FindAllStringSubmatch(value, -1)...)
	}
	for _, m := range matches {
		r, _ := strconv.Atoi(m[1])
		g, _ := strconv.Atoi(m[2])
		b, _ := strconv.Atoi(m[3])
		if isBootstrapBlue(r, g, b) {
			found = append(found, m[0])
		}
	}
	return found
}

// hexColour reads a hex colour of three, four, six or eight digits; the
// alpha digits do not change the hue.
func hexColour(h string) (r, g, b int, ok bool) {
	switch len(h) {
	case 4, 8:
		h = h[:len(h)*3/4]
	}
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return 0, 0, 0, false
	}
	return int(v >> 16 & 0xff), int(v >> 8 & 0xff), int(v & 0xff), true
}

// isBootstrapBlue is the hue-and-saturation test the file comment describes,
// on HSL as CSS defines it.
func isBootstrapBlue(r, g, b int) bool {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	hi, lo := math.Max(rf, math.Max(gf, bf)), math.Min(rf, math.Min(gf, bf))
	if hi == lo {
		return false
	}
	d, l := hi-lo, (hi+lo)/2
	s := d / (1 - math.Abs(2*l-1))
	var h float64
	switch hi {
	case rf:
		h = math.Mod((gf-bf)/d, 6)
	case gf:
		h = (bf-rf)/d + 2
	default:
		h = (rf-gf)/d + 4
	}
	h = math.Mod(h*60+360, 360)
	return h >= 212 && h <= 220 && s >= 0.4
}

var (
	reClassAttr = regexp.MustCompile(`(?:\bclass|:class)="([^"]*)"`)
	reJSString  = regexp.MustCompile("'([^'\\\\\\n]*)'|\"([^\"\\\\\\n]*)\"|`([^`\\\\]*)`")
	reWord      = regexp.MustCompile(`[A-Za-z][\w-]*`)
	reNot       = regexp.MustCompile(`:not\([^)]*\)`)
	reClass     = regexp.MustCompile(`\.([A-Za-z_][\w-]*)`)
	reThemeAttr = regexp.MustCompile(`\[(data-bs-[\w-]+)`)
	// A Go template action, such as {{if .Is "overview"}} or {{end}}.
	reTemplateAction = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
)

// markupVocabulary is the words this guard takes for the console's classes:
// the words of the templates' class and :class attributes written in double
// quotes, read with every Go template action replaced by a space, so that a
// quote inside an action, as in {{if .Is "overview"}}, does not end the
// attribute early; and the words of the strings in the console's own scripts,
// where a string with a backslash in it is not read whole. It over-counts --
// a word in a message reads as a class, and both branches of an {{if}} count
// -- which errs towards checking a Bootstrap rule the markup never reaches.
// It misses a class whose name is completed only when the page is drawn:
// text-bg-{{.Status.Tone}} is read as text-bg- and the wizard's
// :class="'probe-' + c.outcome" as probe-, neither of which is a class, so a
// Bootstrap rule only such a class reaches is not checked.
func markupVocabulary(t *testing.T, web string) map[string]bool {
	t.Helper()
	words := map[string]bool{}
	add := func(text string) {
		for _, w := range reWord.FindAllString(text, -1) {
			words[w] = true
		}
	}
	templates, err := filepath.Glob(filepath.Join(web, "templates", "*.html"))
	if err != nil || len(templates) == 0 {
		t.Fatalf("no templates under %s: %v", web, err)
	}
	for _, f := range templates {
		text := readText(t, f)
		for _, m := range reClassAttr.FindAllStringSubmatch(reTemplateAction.ReplaceAllString(text, " "), -1) {
			add(m[1])
		}
		if strings.Contains(text, "data-bs-") {
			words["data-bs-"] = true
		}
	}
	scripts, err := filepath.Glob(filepath.Join(web, "static", "*.js"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range scripts {
		if strings.HasSuffix(f, ".min.js") {
			continue // vendored: Alpine adds no Bootstrap class
		}
		for _, m := range reJSString.FindAllStringSubmatch(readText(t, f), -1) {
			add(m[1] + " " + m[2] + " " + m[3])
		}
	}
	return words
}

// selectorReachable reports whether the markup can match sel: every class it
// requires is in the vocabulary, and a Bootstrap theme attribute it names is
// used.
func selectorReachable(sel string, vocabulary map[string]bool) bool {
	if reThemeAttr.MatchString(sel) && !vocabulary["data-bs-"] {
		return false
	}
	for _, m := range reClass.FindAllStringSubmatch(reNot.ReplaceAllString(sel, ""), -1) {
		if !vocabulary[m[1]] {
			return false
		}
	}
	return true
}

func readText(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
