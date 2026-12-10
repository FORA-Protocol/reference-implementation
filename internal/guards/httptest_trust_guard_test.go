// Guard: trusting the httptest certificate has one home.
//
// Every httptest TLS server presents the same certificate, and a test reaches
// one only by trusting it. internal/testutil/httptesttls builds that trust: the
// pool, its PEM, a client and a transport over it, and the process-wide
// fallback roots. Before
// it existed, internal/testutil, the forawellknown fixtures and the console's
// site check test each built their own copy, and the Elasticsearch stand-in
// encoded the certificate itself. This guard refuses the forms those copies
// took, listed at httptestTrustSites, anywhere else in src/ and internal/,
// tests included, since tests are where the copies were. It also refuses a
// pool taken from the system roots and a certificate or PEM added to a pool.
package guards

import (
	"go/ast"
	"slices"
	"strings"
	"testing"
)

// httptestTrustHome is the one package allowed to build trust in the httptest
// certificate.
const httptestTrustHome = "internal/testutil/httptesttls/"

// httptestTrustExempt names the files outside httptestTrustHome that build a
// certificate pool for a reason other than trusting the httptest certificate.
// It only shrinks: TestMeta_HTTPTestTrustExemptionsOnlyShrink pins it.
var httptestTrustExempt = map[string]string{
	"src/exchange/internal/seatsetup/world_test.go": "mints its own certificate authority for the seat hostnames, and trusts that authority, not the httptest certificate",
	"internal/tlstrust/tlstrust.go":                 "builds a hop's roots from the CA file a setting names (tlstrust.CARootsFile, tlstrust.TransportTrusting), for the Broker's Elasticsearch connection and fora-seat's read of the console's status route",
}

// httptestTrustExemptCeiling is the size httptestTrustExempt may not exceed.
// Lower it with the change that removes an entry; never raise it.
const httptestTrustExemptCeiling = 2

// httptestTrustSites reports every way f builds trust in a certificate, as one
// short description per site.
//
// The three crypto/x509 functions resolve the import, so an alias or a
// dot-import is counted too. The three *x509.CertPool methods that add to a
// pool, AppendCertsFromPEM, AddCert and AddCertWithConstraint, are matched by
// method name, because the receiver's type needs type information an AST does
// not carry; no type in this repository declares a method of any of these
// names. The httptest forms are matched by shape, for the
// same reason: a
// method named Certificate called with no arguments is the httptest server's
// (embedded in a fixture type or not), and nothing else in this repository has
// one; a Client's Transport asserted to *http.Transport, by a type assertion or
// a type switch with that case, is the httptest server client's trusting
// transport taken in hand to copy or change, whatever the code does with it
// afterwards. The client or its transport may be named first: an identifier
// assigned from X.Client(), or from that client's Transport, anywhere in the
// same function declaration counts as that expression there. A client copied
// to a second identifier, stored in a field, passed to another function, or
// named in a function literal outside a function declaration is not followed,
// so those forms are not detected.
func httptestTrustSites(f *ast.File) []string {
	var sites []string
	for _, fn := range []string{"NewCertPool", "SetFallbackRoots", "SystemCertPool"} {
		for range countSelectorCalls(f, "crypto/x509", fn) {
			sites = append(sites, "x509."+fn)
		}
	}
	for _, decl := range f.Decls {
		var clients takenNames
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			clients = clientNames(fn.Body)
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				sites = append(sites, methodTrustSites(node)...)
			case *ast.TypeAssertExpr:
				if isClientTransportAssertion(node, clients) {
					sites = append(sites, ".Client().Transport.(*http.Transport)")
				}
			case *ast.TypeSwitchStmt:
				if isClientTransportTypeSwitch(node, clients) {
					sites = append(sites, "switch .Client().Transport.(type) { case *http.Transport }")
				}
			}
			return true
		})
	}
	return sites
}

// methodTrustSites reports the description of call when it is one of the
// methods httptestTrustSites matches by name, and nothing otherwise.
func methodTrustSites(call *ast.CallExpr) []string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	switch {
	case !ok:
		return nil
	case sel.Sel.Name == "Certificate" && len(call.Args) == 0:
		return []string{"(*httptest.Server).Certificate"}
	case sel.Sel.Name == "AppendCertsFromPEM", sel.Sel.Name == "AddCert", sel.Sel.Name == "AddCertWithConstraint":
		return []string{"(*x509.CertPool)." + sel.Sel.Name}
	}
	return nil
}

// takenNames are the identifiers a function assigns from X.Client() (clients)
// and from such a client's Transport (transports).
type takenNames struct {
	clients    map[string]bool
	transports map[string]bool
}

// clientNames finds the takenNames of body, assigned with := or = or a var
// declaration, closures included. Clients are found first, so a transport
// taken from a client named in body counts too.
func clientNames(body *ast.BlockStmt) takenNames {
	names := takenNames{clients: map[string]bool{}, transports: map[string]bool{}}
	note := func(into map[string]bool, matches func(ast.Expr) bool) {
		ast.Inspect(body, func(n ast.Node) bool {
			lhs, rhs := assignedPairs(n)
			for i, value := range rhs {
				if id, ok := lhs[i].(*ast.Ident); ok && matches(value) {
					into[id.Name] = true
				}
			}
			return true
		})
	}
	note(names.clients, isClientCall)
	note(names.transports, func(e ast.Expr) bool { return isClientTransport(e, names) })
	return names
}

// assignedPairs returns the names and values of n when n is an assignment or a
// var declaration that gives each name one value, and nothing otherwise.
func assignedPairs(n ast.Node) (lhs, rhs []ast.Expr) {
	switch node := n.(type) {
	case *ast.AssignStmt:
		if len(node.Lhs) == len(node.Rhs) {
			return node.Lhs, node.Rhs
		}
	case *ast.ValueSpec:
		if len(node.Names) == len(node.Values) {
			lhs = make([]ast.Expr, len(node.Names))
			for i, name := range node.Names {
				lhs[i] = name
			}
			return lhs, node.Values
		}
	}
	return nil, nil
}

// isClientTransportAssertion reports whether e asserts a client's transport,
// as isClientTransport reads one, to *T.Transport.
func isClientTransportAssertion(e ast.Expr, clients takenNames) bool {
	assert, ok := e.(*ast.TypeAssertExpr)
	return ok && isStarTransport(assert.Type) && isClientTransport(assert.X, clients)
}

// isClientTransportTypeSwitch reports whether sw switches on the type of a
// client's transport, as isClientTransport reads one, and has a case for
// *T.Transport.
func isClientTransportTypeSwitch(sw *ast.TypeSwitchStmt, clients takenNames) bool {
	var assert *ast.TypeAssertExpr
	switch stmt := sw.Assign.(type) {
	case *ast.ExprStmt:
		assert, _ = stmt.X.(*ast.TypeAssertExpr)
	case *ast.AssignStmt:
		if len(stmt.Rhs) == 1 {
			assert, _ = stmt.Rhs[0].(*ast.TypeAssertExpr)
		}
	}
	if assert == nil || !isClientTransport(assert.X, clients) {
		return false
	}
	for _, clause := range sw.Body.List {
		if cc, ok := clause.(*ast.CaseClause); ok && slices.ContainsFunc(cc.List, isStarTransport) {
			return true
		}
	}
	return false
}

// isStarTransport reports whether e is *T.Transport, as *http.Transport is.
func isStarTransport(e ast.Expr) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	typ, ok := star.X.(*ast.SelectorExpr)
	return ok && typ.Sel.Name == "Transport"
}

// isClientTransport reports whether e is X.Client().Transport, c.Transport for
// a client c in names, or a transport t in names.
func isClientTransport(e ast.Expr, names takenNames) bool {
	if id, isIdent := e.(*ast.Ident); isIdent {
		return names.transports[id.Name]
	}
	field, ok := e.(*ast.SelectorExpr)
	if !ok || field.Sel.Name != "Transport" {
		return false
	}
	if id, isIdent := field.X.(*ast.Ident); isIdent {
		return names.clients[id.Name]
	}
	return isClientCall(field.X)
}

// isClientCall reports whether e is X.Client() with no arguments.
func isClientCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	return ok && method.Sel.Name == "Client"
}

// TestHTTPTestTrustHasOneHome fails for every file outside httptesttls and the
// exemptions that builds its own trust in a certificate.
func TestHTTPTestTrustHasOneHome(t *testing.T) {
	t.Parallel()
	forEachAppAndTestFile(t, func(rel string, f *ast.File) {
		if _, exempt := httptestTrustExempt[rel]; exempt || strings.HasPrefix(rel, httptestTrustHome) {
			return
		}
		for _, site := range httptestTrustSites(f) {
			t.Errorf("%s calls %s: trust in the httptest certificate is built only in %s "+
				"(Roots, PEM, Client, Transport, TrustProcess), and trust in another certificate "+
				"authority only through a service's CA-file setting", rel, site, httptestTrustHome)
		}
	})
}

// TestMeta_HTTPTestTrustExemptionsOnlyShrink pins the exemption list: it may
// not grow past its ceiling, every entry carries a reason, and every entry
// names a file that exists and still needs the exemption. An entry that
// outlives its cause would quietly exempt a file that later builds a second
// copy of the trust.
func TestMeta_HTTPTestTrustExemptionsOnlyShrink(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	assertExemptionsOnlyShrink(t, "httptestTrustExempt", httptestTrustExempt, httptestTrustExemptCeiling,
		func(rel string) bool { return len(httptestTrustSites(parseGoFile(t, root, rel))) > 0 })
}

// TestMeta_HTTPTestTrustDetectorSeesEveryForm feeds the detector each form it
// must refuse, and one it must not, so a detector that stops matching a form
// fails here rather than reporting a clean tree.
func TestMeta_HTTPTestTrustDetectorSeesEveryForm(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		src  string
		want []string
	}{
		{
			"pool", "package p\nimport \"crypto/x509\"\nvar _ = x509.NewCertPool()\n",
			[]string{"x509.NewCertPool"},
		},
		{
			"aliased pool", "package p\nimport cx \"crypto/x509\"\nvar _ = cx.NewCertPool()\n",
			[]string{"x509.NewCertPool"},
		},
		{
			"dot-imported fallback roots", "package p\nimport . \"crypto/x509\"\nfunc f() { SetFallbackRoots(nil) }\n",
			[]string{"x509.SetFallbackRoots"},
		},
		{
			"system pool", "package p\nimport \"crypto/x509\"\nvar _, _ = x509.SystemCertPool()\n",
			[]string{"x509.SystemCertPool"},
		},
		{
			"PEM appended to a pool", "package p\nimport \"crypto/x509\"\n" +
				"func f(p *x509.CertPool, b []byte) { _ = p.AppendCertsFromPEM(b) }\n",
			[]string{"(*x509.CertPool).AppendCertsFromPEM"},
		},
		{
			"certificate added to a pool", "package p\nimport \"crypto/x509\"\n" +
				"func f(p *x509.CertPool, c *x509.Certificate) { p.AddCert(c) }\n",
			[]string{"(*x509.CertPool).AddCert"},
		},
		{
			"certificate added to a pool with a constraint", "package p\nimport \"crypto/x509\"\n" +
				"func f(p *x509.CertPool, c *x509.Certificate) { p.AddCertWithConstraint(c, nil) }\n",
			[]string{"(*x509.CertPool).AddCertWithConstraint"},
		},
		{
			"server certificate", "package p\nfunc f(s interface{ Certificate() any }) { _ = s.Certificate() }\n",
			[]string{"(*httptest.Server).Certificate"},
		},
		{
			"cloned client transport", "package p\nimport \"net/http\"\n" +
				"func f(s interface{ Client() *http.Client }) { _ = s.Client().Transport.(*http.Transport).Clone() }\n",
			[]string{".Client().Transport.(*http.Transport)"},
		},
		{
			"client transport cloned in a later statement", "package p\nimport \"net/http\"\n" +
				"func f(s interface{ Client() *http.Client }) {\n" +
				"\tbase, ok := s.Client().Transport.(*http.Transport)\n" +
				"\tif ok {\n\t\t_ = base.Clone()\n\t}\n}\n",
			[]string{".Client().Transport.(*http.Transport)"},
		},
		{
			"client named first, its transport asserted", "package p\nimport \"net/http\"\n" +
				"func f(s interface{ Client() *http.Client }) {\n" +
				"\tc := s.Client()\n\t_ = c.Transport.(*http.Transport).Clone()\n}\n",
			[]string{".Client().Transport.(*http.Transport)"},
		},
		{
			"client transport named first, then asserted", "package p\nimport \"net/http\"\n" +
				"func f(s interface{ Client() *http.Client }) {\n" +
				"\ttr := s.Client().Transport\n\t_ = tr.(*http.Transport).Clone()\n}\n",
			[]string{".Client().Transport.(*http.Transport)"},
		},
		{
			"transport of a named client named first, taken by a type switch", "package p\nimport \"net/http\"\n" +
				"func f(s interface{ Client() *http.Client }) {\n" +
				"\tc := s.Client()\n\tvar tr = c.Transport\n\tswitch tr.(type) {\n\tcase *http.Transport:\n\t}\n}\n",
			[]string{"switch .Client().Transport.(type) { case *http.Transport }"},
		},
		{"a transport named from a client built here, asserted", "package p\nimport \"net/http\"\n" +
			"func f() {\n\tc := &http.Client{}\n\ttr := c.Transport\n\t_, _ = tr.(*http.Transport)\n}\n", nil},
		{
			"client declared with var, its transport taken by a type switch", "package p\nimport \"net/http\"\n" +
				"func f(s interface{ Client() *http.Client }) {\n" +
				"\tvar c = s.Client()\n\tswitch c.Transport.(type) {\n\tcase *http.Transport:\n\t}\n}\n",
			[]string{"switch .Client().Transport.(type) { case *http.Transport }"},
		},
		{"a client built here, its transport asserted", "package p\nimport \"net/http\"\n" +
			"func f() {\n\tc := &http.Client{}\n\t_, _ = c.Transport.(*http.Transport)\n}\n", nil},
		{"client transport replaced, not asserted", "package p\nimport \"net/http\"\n" +
			"func f(s interface{ Client() *http.Client }, tr *http.Transport) { s.Client().Transport = tr }\n", nil},
		{
			"client transport taken by a type switch", "package p\nimport \"net/http\"\n" +
				"func f(s interface{ Client() *http.Client }) {\n" +
				"\tswitch tr := s.Client().Transport.(type) {\n\tcase *http.Transport:\n\t\t_ = tr.Clone()\n\t}\n}\n",
			[]string{"switch .Client().Transport.(type) { case *http.Transport }"},
		},
		{"type switch on a client transport with no *Transport case", "package p\nimport \"net/http\"\n" +
			"func f(s interface{ Client() *http.Client }) {\n" +
			"\tswitch s.Client().Transport.(type) {\n\tcase nil:\n\t}\n}\n", nil},
		{"cloned default transport", "package p\nimport \"net/http\"\n" +
			"func f() { _ = http.DefaultTransport.(*http.Transport).Clone() }\n", nil},
	}
	for _, c := range cases {
		got := httptestTrustSites(parseSnippet(t, c.src))
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: detector found %v, want %v", c.name, got, c.want)
		}
	}
}
