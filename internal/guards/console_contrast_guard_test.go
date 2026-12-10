// Structural guard: text on a fill in console.css meets WCAG AA contrast.
//
// WCAG 2.2 at level AA asks for a contrast of at least 4.5:1 between text and
// what is behind it, 3:1 for large text (success criterion 1.4.3), and 3:1 for
// the graphics that identify a control (1.4.11). The brand kit,
// https://fora-protocol.org/brand/, puts small white text on a blue fill on
// #3d58d6 for that reason: white on the brighter #4f6df5 falls short.
//
// This guard reads every style rule of console.css, those inside @media and
// @supports included, and in each rule these pairs of a foreground and the
// fill behind it on the same element:
//   - color with background-color;
//   - color with background;
//   - --bs-btn-color with --bs-btn-bg, the text and fill Bootstrap's .btn
//     draws at rest.
//
// A var() is looked up in the rule's own declarations, then in the :root of
// console.css, then in the :root of bootstrap.min.css, which console.css
// overrides because it loads second. When both colours of a pair are one
// opaque colour, the pair must reach 4.5:1, whatever the size of the text.
// The sidebar's collapse button is held to 3:1 instead, because it holds an
// icon and no text; the guard checks that the button in layout.html holds an
// icon template and nothing else.
//
// The rules named in requiredPairs must each have a pair that is compared, so
// moving one of their fills into another rule, or writing it in a form that is
// not compared, fails the guard instead of leaving it unchecked. A single
// colour written in a form the guard cannot read, such as hsl() or a colour's
// name, fails it too, as does a var() that nothing sets.
//
// The guard does not check:
//   - hover, keyboard focus, a press or a disabled control: a selector that
//     names :hover, :focus, :focus-visible, :focus-within, :active or
//     :disabled outside :not() is not read, and neither are Bootstrap's
//     --bs-btn-hover-*, --bs-btn-active-* and --bs-btn-disabled-* pairs. The
//     brand kit lets a button brighten to #4f6df5 on hover, Bootstrap draws a
//     button with keyboard focus in its hover colours, and WCAG asks nothing
//     of a disabled control. Bootstrap also draws the active colours at rest,
//     on a button that is .active, .show or a checked .btn-check; the guard
//     does not look for those in the markup;
//   - a pair whose text colour or fill is not one opaque colour: transparent,
//     none, inherit, currentColor, a colour with alpha below 1, color-mix(),
//     an image or a background of several parts. Such a pair is passed over;
//   - a text colour and a fill that come from different rules, from a parent
//     or from Bootstrap's own rules; opacity; any other property that colours
//     text or paints behind it, such as -webkit-text-fill-color, an inset
//     box-shadow or the fill of SVG text; Bootstrap's other component
//     variables; and a colour a template or a script sets;
//   - a rule inside an at-rule other than @media and @supports.
package guards

import (
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The contrast WCAG 2.2 asks at level AA of text (1.4.3) and of the graphics
// that identify a control (1.4.11).
const (
	textContrast = 4.5
	iconContrast = 3.0
)

// requiredPairs are the rules whose pair this guard must find and compare,
// written as console.css writes them, with the contrast each must reach: a
// primary button, the chosen option of a segmented control, the active sidebar
// section, the first and last days of a chosen period, and the sidebar's
// collapse button, whose foreground is an icon. Any other rule's pair must
// reach textContrast.
var requiredPairs = map[string]float64{
	".btn-primary":               textContrast,
	".seg input:checked + label": textContrast,
	".sections .nav-link.active": textContrast,
	".daterange-day.is-edge":     textContrast,
	".sidebar-toggle":            iconContrast,
}

// colourPairs are the foreground and fill properties read together from one
// rule.
var colourPairs = []struct{ text, fill string }{
	{"color", "background-color"},
	{"color", "background"},
	{"--bs-btn-color", "--bs-btn-bg"},
}

var (
	// A selector for a state other than rest: the pointer over the element,
	// keyboard focus, a press or a disabled control.
	reInteraction = regexp.MustCompile(`:(?:hover|focus|focus-visible|focus-within|active|disabled)\b`)
	reVarCall     = regexp.MustCompile(`^var\(\s*(--[\w-]+)\s*(?:,(.*))?\)$`)
	reHexValue    = regexp.MustCompile(`^#([0-9a-f]{3,4}|[0-9a-f]{6}|[0-9a-f]{8})$`)
	reRGBValue    = regexp.MustCompile(
		`^rgba?\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})\s*(?:,\s*([\d.]+%?)\s*)?\)$`,
	)
	reCollapseButton = regexp.MustCompile(`(?s)<button\b[^>]*\bclass="[^"]*\bsidebar-toggle\b[^"]*"[^>]*>(.*?)</button>`)
	reIconTemplate   = regexp.MustCompile(`\{\{template "icon-[\w-]+"\}\}`)
)

func TestConsoleTextOnAFillMeetsWCAGAA(t *testing.T) {
	t.Parallel()
	web := filepath.Join(repoRoot(t), consoleWeb)
	bootstrap := parseStylesheet(readText(t, filepath.Join(web, "static", "bootstrap.min.css")))
	theme := parseStylesheet(readText(t, filepath.Join(web, "static", "console.css")))
	root := rootVariables(t, bootstrap, theme)
	required := make(map[string]float64, len(requiredPairs))
	for sel, need := range requiredPairs {
		required[splitSelectors(sel)[0]] = need
	}
	compared := map[string]bool{}
	for _, r := range theme {
		compareRule(t, r, root, required, compared)
	}
	for _, sel := range slices.Sorted(maps.Keys(required)) {
		if !compared[sel] {
			t.Errorf("console.css no longer gives %s a text colour and an opaque fill in one rule, "+
				"so its contrast is not checked", sel)
		}
	}
	collapseButtonHoldsOnlyAnIcon(t, web)
}

// rootVariables is every custom property set on :root, bootstrap.min.css's
// first and then console.css's, which overrides them as it loads second.
func rootVariables(t *testing.T, bootstrap, theme []cssRule) map[string]string {
	t.Helper()
	vars := map[string]string{}
	for _, sheet := range [][]cssRule{bootstrap, theme} {
		for prop, value := range declarationsBySelector(sheet)[":root"] {
			if strings.HasPrefix(prop, "--") {
				vars[prop] = value
			}
		}
	}
	if len(vars) == 0 {
		t.Fatal("neither stylesheet sets a custom property on :root, so no var() can be read")
	}
	return vars
}

// compareRule compares every pair a rule declares for its selectors at rest,
// and records each selector whose pair it compared.
func compareRule(
	t *testing.T,
	r cssRule,
	root map[string]string,
	required map[string]float64,
	compared map[string]bool,
) {
	t.Helper()
	resting := restingSelectors(r.selectors)
	if len(resting) == 0 {
		return
	}
	for _, p := range colourPairs {
		text, hasText := r.decls[p.text]
		fill, hasFill := r.decls[p.fill]
		if !hasText || !hasFill {
			continue
		}
		ratio, ok, err := pairContrast(text, fill, r.decls, root)
		if err != nil {
			t.Errorf("console.css gives %s a %s and %s this guard cannot read: %v",
				strings.Join(resting, ", "), p.text, p.fill, err)
			continue
		}
		if !ok {
			continue
		}
		for _, sel := range resting {
			compared[sel] = true
		}
		if need := barOf(resting, required); ratio < need {
			t.Errorf("console.css draws %s %s on %s at %.2f:1, below %.1f:1",
				strings.Join(resting, ", "), p.text, p.fill, ratio, need)
		}
	}
}

// restingSelectors drops the selectors of a state other than rest; a state
// inside :not() does not count.
func restingSelectors(selectors []string) []string {
	var resting []string
	for _, sel := range selectors {
		if !reInteraction.MatchString(reNot.ReplaceAllString(sel, "")) {
			resting = append(resting, sel)
		}
	}
	return resting
}

// barOf is the highest contrast any of the selectors must reach.
func barOf(selectors []string, required map[string]float64) float64 {
	bar := 0.0
	for _, sel := range selectors {
		need, ok := required[sel]
		if !ok {
			need = textContrast
		}
		bar = math.Max(bar, need)
	}
	return bar
}

// pairContrast is the contrast of a text colour on a fill. ok is false when
// either is not one opaque colour, so the pair is passed over.
func pairContrast(text, fill string, own, root map[string]string) (ratio float64, ok bool, err error) {
	fg, fgOK, err := readColour(text, own, root)
	if err != nil {
		return 0, false, err
	}
	bg, bgOK, err := readColour(fill, own, root)
	if err != nil {
		return 0, false, err
	}
	if !fgOK || !bgOK {
		return 0, false, nil
	}
	return contrastRatio(fg, bg), true, nil
}

// readColour reads a value as one opaque colour. ok is false, with no error,
// for a value that is not one opaque colour; an error is a single colour this
// guard cannot read, or a var() nothing sets.
func readColour(value string, own, root map[string]string) (c [3]int, ok bool, err error) {
	v, err := resolveVar(value, own, root)
	if err != nil {
		return c, false, err
	}
	v = strings.ToLower(v)
	if notOneColour(v) {
		return c, false, nil
	}
	if m := reHexValue.FindStringSubmatch(v); m != nil {
		return hexOpaque(m[1])
	}
	if m := reRGBValue.FindStringSubmatch(v); m != nil {
		return rgbOpaque(m)
	}
	return c, false, fmt.Errorf("%q is a colour this guard cannot read; write it as a hex or rgb()", v)
}

// resolveVar follows var() through the rule's own custom properties, then
// :root, then the fallback the call gives.
func resolveVar(value string, own, root map[string]string) (string, error) {
	v := strings.TrimSpace(value)
	for range 8 {
		m := reVarCall.FindStringSubmatch(v)
		if m == nil {
			return v, nil
		}
		next, ok := own[m[1]]
		if !ok {
			next, ok = root[m[1]]
		}
		if !ok {
			next, ok = m[2], m[2] != ""
		}
		if !ok {
			return "", fmt.Errorf("%s is set by no rule and has no fallback", m[1])
		}
		v = strings.TrimSpace(next)
	}
	return "", fmt.Errorf("%s nests var() more than 8 deep", value)
}

// notOneColour reports a value that is not a single opaque colour, which the
// guard passes over.
func notOneColour(v string) bool {
	switch v {
	case "transparent", "none", "inherit", "currentcolor":
		return true
	}
	for _, part := range []string{"color-mix(", "url(", "gradient("} {
		if strings.Contains(v, part) {
			return true
		}
	}
	parts := 0
	for _, layer := range splitTopLevel(v, ',') {
		for _, part := range splitTopLevel(strings.TrimSpace(layer), ' ') {
			if strings.TrimSpace(part) != "" {
				parts++
			}
		}
	}
	return parts > 1
}

// hexOpaque reads a hex colour's digits; one whose alpha digits are not all f
// is not opaque.
func hexOpaque(digits string) (c [3]int, ok bool, err error) {
	switch len(digits) {
	case 4:
		if digits[3] != 'f' {
			return c, false, nil
		}
	case 8:
		if digits[6:] != "ff" {
			return c, false, nil
		}
	}
	r, g, b, read := hexColour(digits)
	if !read {
		return c, false, fmt.Errorf("#%s is not a colour", digits)
	}
	return [3]int{r, g, b}, true, nil
}

// rgbOpaque reads the matched rgb() or rgba(); an alpha below 1 is not opaque.
func rgbOpaque(m []string) (c [3]int, ok bool, err error) {
	for i := range c {
		n, convErr := strconv.Atoi(m[i+1])
		if convErr != nil || n > 255 {
			return c, false, fmt.Errorf("%q is not a colour", m[0])
		}
		c[i] = n
	}
	if alpha := m[4]; alpha != "" {
		a, convErr := strconv.ParseFloat(strings.TrimSuffix(alpha, "%"), 64)
		if convErr != nil {
			return c, false, fmt.Errorf("%q has no readable alpha", m[0])
		}
		if strings.HasSuffix(alpha, "%") {
			a /= 100
		}
		if a < 1 {
			return c, false, nil
		}
	}
	return c, true, nil
}

// contrastRatio is the WCAG 2.2 contrast ratio of two colours.
func contrastRatio(a, b [3]int) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// luminance is a colour's relative luminance as WCAG 2.2 defines it.
func luminance(c [3]int) float64 {
	channel := func(v int) float64 {
		s := float64(v) / 255
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*channel(c[0]) + 0.7152*channel(c[1]) + 0.0722*channel(c[2])
}

// collapseButtonHoldsOnlyAnIcon holds the premise of the collapse button's
// lower bar: the button in layout.html holds icon templates and no text.
func collapseButtonHoldsOnlyAnIcon(t *testing.T, web string) {
	t.Helper()
	m := reCollapseButton.FindStringSubmatch(readText(t, filepath.Join(web, "templates", "layout.html")))
	if m == nil {
		t.Fatal(`layout.html has no <button class="sidebar-toggle">, so nothing holds its 3:1 bar`)
	}
	if rest := strings.TrimSpace(reIconTemplate.ReplaceAllString(m[1], "")); rest != "" {
		t.Errorf("the sidebar's collapse button holds %q besides its icon, so it needs %.1f:1, not %.1f:1",
			rest, textContrast, iconContrast)
	}
}
