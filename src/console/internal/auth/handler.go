package auth

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/oidcup"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/session"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/repo"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/console/internal/tenant"
)

// returnTo is what a sign-in carries across the trip to the provider: the path
// to come back to, so a link into a deep page survives the trip, and the
// console hostname the sign-in started on. The path is always a path on this
// console, checked by safeReturn before it is sealed.
type returnTo struct {
	Path string `json:"path"`
	Host string `json:"host"`
}

// errOtherHost is a callback on another hostname than the one its sign-in
// started on. The code is never exchanged, and the sign-in starts again on this
// hostname.
var errOtherHost = errors.New("auth: the sign-in started on another console hostname")

// Route paths.
const (
	LoginPath    = "/login"
	CallbackPath = "/auth/callback"
	LogoutPath   = "/logout"
	// SignedOutPath is where the provider sends the browser once it has
	// ended its session, so it is registered there as a post-logout address.
	// It goes straight on to sign in again.
	SignedOutPath = "/signed-out"
)

// Upstream is the login provider: it signs a person in, and ends their session
// there when they sign out. It is declared in the tenant package, because each
// console hostname has its own.
type Upstream = tenant.Upstream

// Handler serves the sign-in and sign-out routes and gates every other page.
//
// Each console hostname has its own login client. The handler holds none of
// them: every route takes the client of the request's tenant, which the tenant
// middleware put in the request context.
type Handler struct {
	// issuer is the provider's issuer, the only one a session may carry.
	issuer   string
	accounts repo.AccountRepo
	cookies  cookieWriter
	// renderSignedOut draws the page a sign-out ends on when the provider has
	// no logout address to send the browser to.
	renderSignedOut http.HandlerFunc
	// afterLogin is where a person lands when the sign-in carried no return
	// path of its own.
	afterLogin string
	// renderError shows a failure as a page rather than as a bare status, so a
	// person who cannot sign in reads a sentence instead of a number.
	renderError func(w http.ResponseWriter, r *http.Request, status int, message string)
}

// Config wires the handler.
type Config struct {
	// Upstream is the current tenant's configured login client. Only its
	// issuer is kept: every hostname's client has that same issuer, and a
	// session must name it. Each sign-in goes through the client of the
	// request's own tenant.
	Upstream        Upstream
	RenderSignedOut http.HandlerFunc
	Accounts        repo.AccountRepo
	Codec           *session.Codec
	SecureCookies   bool
	AfterLogin      string
	RenderError     func(w http.ResponseWriter, r *http.Request, status int, message string)
	// Clk sources the cookie expiry a browser is told. The sealed expiry is
	// what actually ends a session; this one only stops a browser from keeping
	// a cookie it can no longer use.
	Clk clock.Clock
}

// New builds the handler, refusing a configuration that cannot work.
func New(cfg Config) (*Handler, error) {
	switch {
	case cfg.Upstream == nil:
		return nil, errors.New("auth: an upstream authenticator is required")
	case cfg.Upstream.Issuer() == "":
		return nil, errors.New("auth: the upstream must name its issuer")
	case cfg.RenderSignedOut == nil:
		return nil, errors.New("auth: a signed-out page renderer is required")
	case cfg.Accounts == nil:
		return nil, errors.New("auth: an account repository is required")
	case cfg.Codec == nil:
		return nil, errors.New("auth: a session codec is required")
	case cfg.RenderError == nil:
		return nil, errors.New("auth: an error renderer is required")
	case cfg.Clk == nil:
		return nil, errors.New("auth: a clock is required")
	}
	after := cfg.AfterLogin
	if after == "" {
		after = "/"
	}
	return &Handler{
		issuer:          cfg.Upstream.Issuer(),
		accounts:        cfg.Accounts,
		cookies:         cookieWriter{codec: cfg.Codec, secure: cfg.SecureCookies, clk: cfg.Clk},
		renderSignedOut: cfg.RenderSignedOut,
		afterLogin:      after,
		renderError:     cfg.RenderError,
	}, nil
}

// RegisterRoutes mounts the sign-in and sign-out routes.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+LoginPath, h.login)
	mux.HandleFunc("GET "+CallbackPath, h.callback)
	mux.HandleFunc("POST "+LogoutPath, h.logout)
	mux.HandleFunc("GET "+SignedOutPath, h.signedOutReturn)
}

// tenantOf is the request's tenant and the sign-in flow through its login
// client. It answers 503 and reports false when the request carries no tenant
// or the tenant has no client loaded. The tenant middleware answers 503 for
// both before a request gets here; this keeps the handler from failing on a
// nil client if it ever runs without it.
func (h *Handler) tenantOf(w http.ResponseWriter, r *http.Request) (tenant.Tenant, *oidcup.Flow[returnTo], bool) {
	t, ok := tenant.FromContext(r.Context())
	if !ok || t.Upstream == nil {
		h.renderError(w, r, http.StatusServiceUnavailable,
			"Sign-in is not available on this address yet. Please try again in a minute.")
		return tenant.Tenant{}, nil, false
	}
	flow, err := oidcup.NewFlow[returnTo](oidcup.FlowConfig{
		Upstream: t.Upstream, Jar: h.cookies, Cookie: flowCookie, TTL: flowTTL,
	})
	if err != nil {
		h.fail(w, r, "could not build the sign-in flow", err)
		return tenant.Tenant{}, nil, false
	}
	return t, flow, true
}

// login starts a sign-in through the tenant's own login client: the shared
// flow mints the state, the nonce and the PKCE pair, seals them with the
// return path and the hostname, and names the provider's address.
func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	t, flow, ok := h.tenantOf(w, r)
	if !ok {
		return
	}
	dest, err := flow.Start(w, returnTo{Path: safeReturn(r.URL.Query().Get("next")), Host: t.ConsoleHostname})
	if err != nil {
		h.fail(w, r, "could not start the sign-in", err)
		return
	}
	http.Redirect(w, r, dest, http.StatusFound)
}

// callback finishes a sign-in.
//
// The shared flow compares the state against the sealed copy before the code
// is exchanged. That is what makes the callback the browser's own: a callback a
// third party caused would carry a state this browser never minted, and
// exchanging its code first would sign the person in as whoever that party
// authenticated.
//
// A sign-in that started on another console hostname is sent back to this
// hostname's sign-in, and its code is never exchanged. Its flow cookie is
// host-only, so it reaches this hostname only if somebody carried it here. The
// hostname is sealed in the flow's data, and the shared flow checks it right
// after the state, before the provider is asked anything.
func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	t, flow, ok := h.tenantOf(w, r)
	if !ok {
		return
	}
	back, claims, err := flow.FinishChecked(w, r, func(sealed returnTo) error {
		if sealed.Host != t.ConsoleHostname {
			return errOtherHost
		}
		return nil
	})
	if err == nil {
		// On success startSession has answered the request. Its refusals go
		// through the same classification as the flow's, below.
		err = h.startSession(w, r, t.ClientID, claims, back.Path)
	}
	switch {
	case err == nil:
		return
	case errors.Is(err, oidcup.ErrNoFlow), errors.Is(err, errOtherHost):
		// Expired, cleared, a callback nobody started here, or one that
		// started on another hostname. Sending them to /login rather than
		// showing an error is right for the common case, which is a person who
		// left the tab open too long.
		http.Redirect(w, r, LoginPath, http.StatusFound)
		return
	case errors.Is(err, oidcup.ErrStateMismatch):
		h.renderError(w, r, http.StatusBadRequest, "That sign-in did not start here. Please try again.")
		return
	case errors.Is(err, oidcup.ErrDenied):
		h.renderError(w, r, http.StatusUnauthorized, "The login provider refused the sign-in.")
		return
	default:
		h.fail(w, r, "the sign-in could not be completed", err)
	}
}

// startSession records the account and seals the session cookie.
//
// Claims from another issuer are refused before anything is recorded. The
// provider's client already refuses such a token; this keeps the console from
// sealing a session its own middleware would refuse, which would send the
// person around the sign-in forever. The refusal is classified as the
// client's own refusal of the same token is, oidcup.ErrExchange, and the
// callback answers both through one switch, so they get one answer.
//
// Claims whose azp is not this hostname's client, clientID, are refused the
// same way, and so are claims with no azp: a token issued to another tenant's
// client must not open a session here. The provider's client checks only the
// token's audience, so this check is the console's own.
func (h *Handler) startSession(
	w http.ResponseWriter, r *http.Request, clientID string, claims oidcup.Claims, returnTo string,
) error {
	if claims.AuthorizedParty != clientID {
		return fmt.Errorf("%w: a sign-in issued to client %q, not %q",
			oidcup.ErrExchange, claims.AuthorizedParty, clientID)
	}
	if claims.Issuer != h.issuer {
		return fmt.Errorf("%w: a sign-in from issuer %q, not %q", oidcup.ErrExchange, claims.Issuer, h.issuer)
	}
	account, err := h.accounts.Upsert(r.Context(), repo.Account{
		Issuer:        claims.Issuer,
		Subject:       claims.Subject,
		Email:         claims.Email,
		EmailVerified: claims.EmailVerified,
		DisplayName:   claims.Name,
	})
	if err != nil {
		return err
	}
	sess := Session{
		Issuer:        account.Issuer,
		Subject:       account.Subject,
		Email:         account.Email,
		EmailVerified: account.EmailVerified,
	}
	if err := h.cookies.Set(w, SessionCookie, sess, sessionTTL); err != nil {
		return err
	}
	dest := returnTo
	if dest == "" {
		dest = h.afterLogin
	}
	http.Redirect(w, r, dest, http.StatusFound)
	return nil
}

// logout clears the session here and ends the one at the login provider. It
// is a POST like every other state change, and the console's cross-origin
// protection refuses one that a third-party page submits: otherwise any site
// could sign the person out with a hidden form.
//
// Clearing the console's cookie alone does not sign anybody out. The provider
// still holds its own session, so the next protected page sends the browser
// there and it comes straight back signed in, without asking. So the browser
// goes to the provider's logout address, which ends that session and sends it
// on to SignedOutPath, and from there to sign in again.
//
// A provider with no logout address leaves only the console's session to end.
// Sending that browser to sign in would sign it straight back in, so it is
// shown the signed-out page instead.
//
// The provider's logout goes through the tenant's own client and returns to
// SignedOutPath on the hostname the sign-out was made on.
func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	t, _, ok := h.tenantOf(w, r)
	if !ok {
		return
	}
	h.cookies.Clear(w, SessionCookie)
	dest := t.Upstream.LogoutURL(t.ConsoleOrigin + SignedOutPath)
	if dest == "" {
		h.renderSignedOut(w, r)
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// signedOutReturn is where the provider sends the browser after ending its
// session. With that session gone, signing in asks for the person's
// credentials again, so the browser goes straight there.
func (h *Handler) signedOutReturn(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, LoginPath, http.StatusSeeOther)
}

// fail logs the cause and shows the person a sentence that names none of it.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, what string, err error) {
	reqctx.FromContext(r.Context()).ErrorContext(r.Context(), "console.auth_failed",
		"what", what, "err", err)
	h.renderError(w, r, http.StatusInternalServerError,
		"Something went wrong on our side. Please try signing in again.")
}

// safeReturn keeps a sign-in from being used as an open redirect.
//
// Only a path on this console is allowed back. A value carrying a scheme, a
// host, or a leading double slash -- which a browser reads as a host -- is
// dropped, and the person lands on the default page instead.
func safeReturn(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return ""
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return ""
	}
	return u.RequestURI()
}
