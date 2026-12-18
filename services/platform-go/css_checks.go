package main

import (
	"fmt"
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// cssDecl represents one parsed CSS property declaration with its 1-based line.
type cssDecl struct {
	prop string
	val  string
	line int
}

// cssRule represents one parsed CSS rule block with media-query context.
type cssRule struct {
	file            string
	selector        string
	selectorLine    int
	inMaxWidthMedia bool
	mediaCond       string
	order           int
	decls           []cssDecl
}

func (r cssRule) decl(prop string) (cssDecl, bool) {
	var found cssDecl
	ok := false
	for _, d := range r.decls {
		if d.prop == prop {
			found = d
			ok = true
		}
	}
	return found, ok
}

type rgbColor struct {
	r, g, b float64 // 0..255
	a       float64 // 0..1
}

var (
	cssImportantRE     = regexp.MustCompile(`(?i)\s*!important\s*$`)
	cssVarCallRE       = regexp.MustCompile(`var\(\s*(--[A-Za-z0-9_-]+)\s*(?:,\s*([^)]+))?\)`)
	cssHexColorRE      = regexp.MustCompile(`#([0-9a-fA-F]{3}|[0-9a-fA-F]{4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})\b`)
	cssRGBColorRE      = regexp.MustCompile(`(?i)rgba?\(\s*([0-9.]+)\s*[,\s]\s*([0-9.]+)\s*[,\s]\s*([0-9.]+)\s*(?:[,/]\s*([0-9.]+%?)\s*)?\)`)
	cssFontSizePxRE    = regexp.MustCompile(`(?i)^([0-9]+(?:\.[0-9]+)?)(px|rem|em)$`)
	cssClassTokenRE    = regexp.MustCompile(`\.[A-Za-z_-][A-Za-z0-9_-]*`)
	cssOpenStateAttrRE = regexp.MustCompile(`(?i)\[\s*(?:data-open|aria-expanded)\s*=\s*['"]?true['"]?\s*\]`)
	cssButtonSelRE     = regexp.MustCompile(`(?i)((^|[\s>+~,(])button\b|\.[a-z0-9_-]*(?:btn|button)[a-z0-9_-]*)`)
	cssInteractiveRE   = regexp.MustCompile(`(?i)((^|[\s>+~,(])(button|a|input|select|textarea|summary)\b|\[role\s*=\s*['"]?button['"]?\]|\.[a-z0-9_-]*(?:btn|button|tab|link|toggle|trigger|chip|pill)[a-z0-9_-]*)`)
	cssLandmarkSelRE   = regexp.MustCompile(`(?i)(^|[\s>+~.,_-])(main|body|html|section|article|dialog|region|content|wrapper|container|root)($|[\s>+~.:,_-])`)
	cssHiddenUsageRE   = regexp.MustCompile(`(?i)(\.hidden\s*=|setAttribute\(\s*['"]hidden['"]|\bhidden\b\s*(=|>))`)
	cssMobileMenuRE    = regexp.MustCompile(`(?i)(mobile|drawer|nav|menu|sheet)`)
	cssToggleBtnRE     = regexp.MustCompile(`(?i)(menu|nav|hamburger|drawer|toggle|trigger).*(btn|button|toggle|trigger)|(btn|button|toggle|trigger).*(menu|nav|hamburger|drawer)`)
)

func stripCSSImportant(val string) string {
	return strings.TrimSpace(cssImportantRE.ReplaceAllString(strings.TrimSpace(val), ""))
}

func stripOpenStateModifier(sel string) (string, bool) {
	changed := false
	cleaned := cssOpenStateAttrRE.ReplaceAllStringFunc(sel, func(string) string {
		changed = true
		return ""
	})
	cleaned = cssClassTokenRE.ReplaceAllStringFunc(cleaned, func(tok string) string {
		low := strings.ToLower(tok)
		if low == ".is-open" || low == ".open" {
			changed = true
			return ""
		}
		return tok
	})
	return strings.TrimSpace(cleaned), changed
}

// runDeterministicCSSChecks runs fast, deterministic CSS & accessibility static
// checks across reviewed CSS files (and optional read-only repo context files).
// Every emitted finding cites a verbatim line from one of the reviewed contents
// so downstream citation verification validates it cleanly.
func runDeterministicCSSChecks(contents []ReviewContentItem, contextFiles []ReviewContentItem) []ReviewFinding {
	cssItems := make([]ReviewContentItem, 0, len(contents))
	for _, item := range contents {
		if isCSSPath(item.Path) && strings.TrimSpace(item.Content) != "" {
			cssItems = append(cssItems, item)
		}
	}
	if len(cssItems) == 0 {
		return nil
	}

	// Order stylesheets in approximate cascade order (tokens/reset/base first)
	// so cross-file rules like :focus-visible vs component box-shadow evaluate
	// consistently regardless of git diff alphabetical order.
	ordered := make([]ReviewContentItem, len(cssItems))
	copy(ordered, cssItems)
	sort.SliceStable(ordered, func(i, j int) bool {
		pi, pj := stylesheetCascadeRank(ordered[i].Path), stylesheetCascadeRank(ordered[j].Path)
		if pi != pj {
			return pi < pj
		}
		return ordered[i].Path < ordered[j].Path
	})

	linesByFile := make(map[string][]string, len(ordered))
	for _, item := range ordered {
		linesByFile[item.Path] = pythonSplitLines(item.Content)
	}

	var allRules []cssRule
	rulesByFile := make(map[string][]cssRule, len(ordered))
	order := 0
	for _, item := range ordered {
		parsed := parseCSSRules(item.Path, item.Content, &order)
		rulesByFile[item.Path] = parsed
		allRules = append(allRules, parsed...)
	}

	// Also parse custom properties from context CSS files (read-only) so token
	// resolution works when tokens.css was not modified in the diff.
	var contextRules []cssRule
	ctxOrder := order
	for _, item := range contextFiles {
		if isCSSPath(item.Path) && strings.TrimSpace(item.Content) != "" {
			contextRules = append(contextRules, parseCSSRules(item.Path, item.Content, &ctxOrder)...)
		}
	}

	vars, varDefs := collectCSSVars(append(append([]cssRule(nil), contextRules...), allRules...))
	themeBG, themeBGName := inferThemeSurface(vars, allRules)

	var findings []ReviewFinding
	findings = append(findings, checkFocusVisibleShadowClobber(allRules, linesByFile)...)
	findings = append(findings, checkHiddenAttrDisplayOverride(allRules, contextRules, contents, contextFiles, linesByFile)...)
	findings = append(findings, checkWCAGContrast(rulesByFile, vars, themeBG, themeBGName, linesByFile)...)
	findings = append(findings, checkCrossFileVarConsumerContrast(allRules, vars, varDefs, contents, contextFiles, linesByFile)...)
	findings = append(findings, checkResponsiveOpenStateLeak(rulesByFile, linesByFile)...)

	return findings
}

func isCSSPath(p string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(p)))
	return ext == ".css"
}

func stylesheetCascadeRank(p string) int {
	base := strings.ToLower(path.Base(p))
	switch {
	case strings.Contains(base, "token") || strings.Contains(base, "var") || strings.Contains(base, "theme"):
		return 0
	case strings.Contains(base, "reset") || strings.Contains(base, "normalize"):
		return 1
	case strings.Contains(base, "base") || strings.Contains(base, "global"):
		return 2
	default:
		return 3
	}
}

func lineTextAt(linesByFile map[string][]string, file string, line int) string {
	lines := linesByFile[file]
	if line < 1 || line > len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[line-1])
}

// stripCSSComments removes /* ... */ comments while preserving newlines so line
// numbers remain 1:1 with the source file.
func stripCSSComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	inSingle := false
	inDouble := false
	for i := 0; i < len(src); i++ {
		ch := src[i]
		if inSingle {
			b.WriteByte(ch)
			if ch == '\\' && i+1 < len(src) {
				i++
				b.WriteByte(src[i])
			} else if ch == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			b.WriteByte(ch)
			if ch == '\\' && i+1 < len(src) {
				i++
				b.WriteByte(src[i])
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if ch == '\'' {
			inSingle = true
			b.WriteByte(ch)
			continue
		}
		if ch == '"' {
			inDouble = true
			b.WriteByte(ch)
			continue
		}
		if ch == '/' && i+1 < len(src) && src[i+1] == '*' {
			i += 2
			for i < len(src) {
				if src[i] == '*' && i+1 < len(src) && src[i+1] == '/' {
					i++
					break
				}
				if src[i] == '\n' {
					b.WriteByte('\n')
				}
				i++
			}
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func parseCSSRules(file, raw string, order *int) []cssRule {
	src := stripCSSComments(raw)
	lineStarts := computeLineStarts(src)
	var out []cssRule
	parseCSSBlock(file, src, 0, len(src), lineStarts, false, "", order, &out)
	return out
}

func computeLineStarts(src string) []int {
	starts := []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func offsetToLine(lineStarts []int, offset int) int {
	if offset < 0 {
		return 1
	}
	lo, hi := 0, len(lineStarts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if lineStarts[mid] <= offset {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo + 1
}

func parseCSSBlock(file, src string, start, end int, lineStarts []int, inMaxWidth bool, mediaCond string, order *int, out *[]cssRule) {
	i := start
	for i < end {
		// Skip whitespace and stray semicolons.
		for i < end && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r' || src[i] == ';') {
			i++
		}
		if i >= end {
			break
		}
		headerStart := i
		// Scan until '{' or ';', respecting quotes and parens.
		inSingle, inDouble := false, false
		parenDepth := 0
		for i < end {
			ch := src[i]
			if inSingle {
				if ch == '\\' {
					i += 2
					continue
				}
				if ch == '\'' {
					inSingle = false
				}
				i++
				continue
			}
			if inDouble {
				if ch == '\\' {
					i += 2
					continue
				}
				if ch == '"' {
					inDouble = false
				}
				i++
				continue
			}
			if ch == '\'' {
				inSingle = true
			} else if ch == '"' {
				inDouble = true
			} else if ch == '(' {
				parenDepth++
			} else if ch == ')' && parenDepth > 0 {
				parenDepth--
			} else if parenDepth == 0 && (ch == '{' || ch == ';') {
				break
			}
			i++
		}
		if i >= end {
			break
		}
		if src[i] == ';' {
			i++
			continue
		}
		header := strings.TrimSpace(src[headerStart:i])
		headerLine := offsetToLine(lineStarts, headerStart)
		// Find matching closing '}'.
		bodyStart := i + 1
		depth := 1
		i = bodyStart
		inSingle, inDouble = false, false
		for i < end && depth > 0 {
			ch := src[i]
			if inSingle {
				if ch == '\\' {
					i += 2
					continue
				}
				if ch == '\'' {
					inSingle = false
				}
				i++
				continue
			}
			if inDouble {
				if ch == '\\' {
					i += 2
					continue
				}
				if ch == '"' {
					inDouble = false
				}
				i++
				continue
			}
			if ch == '\'' {
				inSingle = true
			} else if ch == '"' {
				inDouble = true
			} else if ch == '{' {
				depth++
			} else if ch == '}' {
				depth--
				if depth == 0 {
					break
				}
			}
			i++
		}
		bodyEnd := i
		if i < end && src[i] == '}' {
			i++
		}
		lowerHeader := strings.ToLower(header)
		if strings.HasPrefix(lowerHeader, "@media") {
			cond := strings.TrimSpace(header[len("@media"):])
			childMax := inMaxWidth || strings.Contains(strings.ToLower(cond), "max-width")
			parseCSSBlock(file, src, bodyStart, bodyEnd, lineStarts, childMax, cond, order, out)
			continue
		}
		if strings.HasPrefix(lowerHeader, "@supports") || strings.HasPrefix(lowerHeader, "@layer") || strings.HasPrefix(lowerHeader, "@container") {
			parseCSSBlock(file, src, bodyStart, bodyEnd, lineStarts, inMaxWidth, mediaCond, order, out)
			continue
		}
		if strings.HasPrefix(lowerHeader, "@") {
			// Skip @keyframes, @font-face, @property, etc.
			continue
		}
		decls := parseCSSDecls(src, bodyStart, bodyEnd, lineStarts)
		if len(decls) == 0 {
			continue
		}
		*order++
		*out = append(*out, cssRule{
			file:            file,
			selector:        header,
			selectorLine:    headerLine,
			inMaxWidthMedia: inMaxWidth,
			mediaCond:       mediaCond,
			order:           *order,
			decls:           decls,
		})
	}
}

func parseCSSDecls(src string, start, end int, lineStarts []int) []cssDecl {
	var decls []cssDecl
	i := start
	for i < end {
		for i < end && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r' || src[i] == ';') {
			i++
		}
		if i >= end {
			break
		}
		declStart := i
		inSingle, inDouble := false, false
		parenDepth := 0
		colonIdx := -1
		for i < end {
			ch := src[i]
			if inSingle {
				if ch == '\\' {
					i += 2
					continue
				}
				if ch == '\'' {
					inSingle = false
				}
				i++
				continue
			}
			if inDouble {
				if ch == '\\' {
					i += 2
					continue
				}
				if ch == '"' {
					inDouble = false
				}
				i++
				continue
			}
			if ch == '\'' {
				inSingle = true
			} else if ch == '"' {
				inDouble = true
			} else if ch == '(' {
				parenDepth++
			} else if ch == ')' && parenDepth > 0 {
				parenDepth--
			} else if ch == ':' && colonIdx == -1 && parenDepth == 0 {
				colonIdx = i
			} else if ch == ';' && parenDepth == 0 {
				break
			}
			i++
		}
		declEnd := i
		if i < end && src[i] == ';' {
			i++
		}
		if colonIdx <= declStart || colonIdx >= declEnd {
			continue
		}
		rawProp := strings.TrimSpace(src[declStart:colonIdx])
		prop := rawProp
		if !strings.HasPrefix(rawProp, "--") {
			prop = strings.ToLower(rawProp)
		}
		val := strings.TrimSpace(src[colonIdx+1 : declEnd])
		if prop == "" || val == "" {
			continue
		}
		decls = append(decls, cssDecl{
			prop: prop,
			val:  val,
			line: offsetToLine(lineStarts, declStart),
		})
	}
	return decls
}

type cssVarDef struct {
	file string
	line int
	raw  string
}

func collectCSSVars(rules []cssRule) (map[string]string, map[string]cssVarDef) {
	vars := make(map[string]string)
	defs := make(map[string]cssVarDef)
	for _, r := range rules {
		if r.inMaxWidthMedia {
			continue
		}
		isRootScope := false
		for _, sel := range splitSelectors(r.selector) {
			low := strings.ToLower(strings.TrimSpace(sel))
			if strings.Contains(low, ":root") || low == "html" || low == "body" {
				isRootScope = true
				break
			}
		}
		if !isRootScope {
			continue
		}
		for _, d := range r.decls {
			if strings.HasPrefix(d.prop, "--") {
				val := stripCSSImportant(d.val)
				vars[d.prop] = val
				defs[d.prop] = cssVarDef{file: r.file, line: d.line, raw: val}
			}
		}
	}
	return vars, defs
}

func resolveCSSVar(val string, vars map[string]string, depth int) string {
	cur := stripCSSImportant(val)
	if depth <= 0 || !strings.Contains(cur, "var(") {
		return cur
	}
	replaced := cssVarCallRE.ReplaceAllStringFunc(cur, func(match string) string {
		sub := cssVarCallRE.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		name := sub[1]
		if target, ok := vars[name]; ok && target != "" {
			return target
		}
		if len(sub) >= 3 && strings.TrimSpace(sub[2]) != "" {
			return strings.TrimSpace(sub[2])
		}
		return match
	})
	if replaced == cur {
		return cur
	}
	return resolveCSSVar(replaced, vars, depth-1)
}

func parseColor(raw string, vars map[string]string) (rgbColor, bool) {
	resolved := strings.ToLower(strings.TrimSpace(resolveCSSVar(raw, vars, 8)))
	if resolved == "" || resolved == "transparent" || resolved == "inherit" || resolved == "currentcolor" || resolved == "initial" || resolved == "unset" {
		return rgbColor{}, false
	}
	if strings.Contains(resolved, "gradient(") {
		return rgbColor{}, false
	}
	switch resolved {
	case "white":
		return rgbColor{255, 255, 255, 1}, true
	case "black":
		return rgbColor{0, 0, 0, 1}, true
	}
	if m := cssHexColorRE.FindStringSubmatch(resolved); m != nil {
		h := m[1]
		switch len(h) {
		case 3:
			r, _ := strconv.ParseUint(h[0:1]+h[0:1], 16, 8)
			g, _ := strconv.ParseUint(h[1:2]+h[1:2], 16, 8)
			b, _ := strconv.ParseUint(h[2:3]+h[2:3], 16, 8)
			return rgbColor{float64(r), float64(g), float64(b), 1}, true
		case 4:
			r, _ := strconv.ParseUint(h[0:1]+h[0:1], 16, 8)
			g, _ := strconv.ParseUint(h[1:2]+h[1:2], 16, 8)
			b, _ := strconv.ParseUint(h[2:3]+h[2:3], 16, 8)
			a, _ := strconv.ParseUint(h[3:4]+h[3:4], 16, 8)
			return rgbColor{float64(r), float64(g), float64(b), float64(a) / 255.0}, true
		case 6:
			r, _ := strconv.ParseUint(h[0:2], 16, 8)
			g, _ := strconv.ParseUint(h[2:4], 16, 8)
			b, _ := strconv.ParseUint(h[4:6], 16, 8)
			return rgbColor{float64(r), float64(g), float64(b), 1}, true
		case 8:
			r, _ := strconv.ParseUint(h[0:2], 16, 8)
			g, _ := strconv.ParseUint(h[2:4], 16, 8)
			b, _ := strconv.ParseUint(h[4:6], 16, 8)
			a, _ := strconv.ParseUint(h[6:8], 16, 8)
			return rgbColor{float64(r), float64(g), float64(b), float64(a) / 255.0}, true
		}
	}
	if m := cssRGBColorRE.FindStringSubmatch(resolved); m != nil {
		r, err1 := strconv.ParseFloat(m[1], 64)
		g, err2 := strconv.ParseFloat(m[2], 64)
		b, err3 := strconv.ParseFloat(m[3], 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return rgbColor{}, false
		}
		a := 1.0
		if m[4] != "" {
			if strings.HasSuffix(m[4], "%") {
				pct, err := strconv.ParseFloat(strings.TrimSuffix(m[4], "%"), 64)
				if err == nil {
					a = pct / 100.0
				}
			} else if parsedA, err := strconv.ParseFloat(m[4], 64); err == nil {
				a = parsedA
			}
		}
		if a < 0 {
			a = 0
		} else if a > 1 {
			a = 1
		}
		clampChannel := func(v float64) float64 {
			if v < 0 {
				return 0
			}
			if v > 255 {
				return 255
			}
			return v
		}
		return rgbColor{clampChannel(r), clampChannel(g), clampChannel(b), a}, true
	}
	return rgbColor{}, false
}

func compositeOver(fg, bg rgbColor) rgbColor {
	if fg.a >= 0.999 {
		return rgbColor{fg.r, fg.g, fg.b, 1}
	}
	return rgbColor{
		r: fg.r*fg.a + bg.r*(1-fg.a),
		g: fg.g*fg.a + bg.g*(1-fg.a),
		b: fg.b*fg.a + bg.b*(1-fg.a),
		a: 1,
	}
}

func relativeLuminance(c rgbColor) float64 {
	lin := func(channel float64) float64 {
		s := channel / 255.0
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.r) + 0.7152*lin(c.g) + 0.0722*lin(c.b)
}

func wcagContrastRatio(fg, bg rgbColor) float64 {
	l1 := relativeLuminance(fg)
	l2 := relativeLuminance(bg)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func inferThemeSurface(vars map[string]string, rules []cssRule) (rgbColor, string) {
	// Prefer explicit surface tokens first, then body background.
	for _, name := range []string{"--bg-surface", "--surface", "--bg-base", "--bg-canvas", "--background"} {
		if raw, ok := vars[name]; ok {
			if c, ok := parseColor(raw, vars); ok && c.a >= 0.95 {
				return c, formatHex(c)
			}
		}
	}
	var surface rgbColor
	var surfaceHex string
	for _, r := range rules {
		if r.inMaxWidthMedia {
			continue
		}
		isBody := false
		for _, sel := range splitSelectors(r.selector) {
			s := strings.ToLower(strings.TrimSpace(sel))
			if s == "body" || s == "html" {
				isBody = true
				break
			}
		}
		if !isBody {
			continue
		}
		if bgDecl, ok := r.lastBackgroundDecl(); ok {
			if c, ok := parseColor(bgDecl.val, vars); ok && c.a >= 0.95 {
				surface = c
				surfaceHex = formatHex(c)
			}
		}
	}
	return surface, surfaceHex
}

func formatHex(c rgbColor) string {
	return fmt.Sprintf("#%02x%02x%02x", int(math.Round(c.r)), int(math.Round(c.g)), int(math.Round(c.b)))
}

func (r cssRule) lastBackgroundDecl() (cssDecl, bool) {
	var found cssDecl
	ok := false
	for _, d := range r.decls {
		if d.prop == "background" || d.prop == "background-color" {
			found = d
			ok = true
		}
	}
	return found, ok
}

func splitSelectors(sel string) []string {
	var out []string
	start := 0
	paren, bracket := 0, 0
	inSingle, inDouble := false, false
	for i := 0; i < len(sel); i++ {
		ch := sel[i]
		if inSingle {
			if ch == '\\' {
				i++
				continue
			}
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' {
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case ',':
			if paren == 0 && bracket == 0 {
				if part := strings.TrimSpace(sel[start:i]); part != "" {
					out = append(out, part)
				}
				start = i + 1
			}
		}
	}
	if part := strings.TrimSpace(sel[start:]); part != "" {
		out = append(out, part)
	}
	return out
}

// selectorSpecificity computes a simplified (ids, classes/attrs/pseudo-classes, types) tuple.
func selectorSpecificity(sel string) [3]int {
	var ids, classes, types int
	s := strings.TrimSpace(sel)
	// Strip pseudo-elements ::before etc.
	for _, part := range regexp.MustCompile(`[\s>+~]+`).Split(s, -1) {
		if part == "" || part == "*" {
			continue
		}
		ids += strings.Count(part, "#")
		classes += strings.Count(part, ".")
		classes += strings.Count(part, "[")
		// Count single-colon pseudo-classes (ignoring :: pseudo-elements).
		withoutPseudoEl := regexp.MustCompile(`::[A-Za-z0-9_-]+`).ReplaceAllString(part, "")
		classes += strings.Count(withoutPseudoEl, ":")
		// Leading type selector.
		if len(part) > 0 && ((part[0] >= 'a' && part[0] <= 'z') || (part[0] >= 'A' && part[0] <= 'Z')) {
			types++
		}
	}
	return [3]int{ids, classes, types}
}

func specificityGTE(a, b [3]int) bool {
	if a[0] != b[0] {
		return a[0] > b[0]
	}
	if a[1] != b[1] {
		return a[1] > b[1]
	}
	return a[2] >= b[2]
}

// Check 1: :focus-visible / :focus sets outline: none with box-shadow replacement
// that a later equal/higher-specificity resting interactive rule overwrites (or
// removes outline with no visible indicator at all).
func checkFocusVisibleShadowClobber(rules []cssRule, linesByFile map[string][]string) []ReviewFinding {
	// Index selectors that have an explicit :focus-visible or :focus rule of their own.
	hasExplicitFocus := make(map[string]bool)
	for _, r := range rules {
		for _, sel := range splitSelectors(r.selector) {
			low := strings.ToLower(sel)
			if idx := strings.Index(low, ":focus-visible"); idx > 0 {
				base := strings.TrimSpace(low[:idx])
				hasExplicitFocus[base] = true
			} else if idx := strings.Index(low, ":focus"); idx > 0 && !strings.Contains(low, ":focus-within") {
				base := strings.TrimSpace(low[:idx])
				hasExplicitFocus[base] = true
			}
		}
	}

	// Check whether a global :focus-visible rule provides a visible outline.
	hasGlobalVisibleOutline := false
	for _, r := range rules {
		for _, sel := range splitSelectors(r.selector) {
			if strings.EqualFold(strings.TrimSpace(sel), ":focus-visible") {
				if outDecl, ok := r.decl("outline"); ok {
					ov := strings.ToLower(stripCSSImportant(outDecl.val))
					if ov != "none" && ov != "0" && ov != "0px" {
						hasGlobalVisibleOutline = true
					}
				}
			}
		}
	}

	var findings []ReviewFinding
	for _, r := range rules {
		outlineDecl, hasOutline := r.decl("outline")
		if !hasOutline {
			continue
		}
		outVal := strings.ToLower(stripCSSImportant(outlineDecl.val))
		if outVal != "none" && outVal != "0" && outVal != "0px" {
			continue
		}
		var focusSpec [3]int
		isFocusRule := false
		isFocusVisible := false
		allLandmarks := true
		for _, sel := range splitSelectors(r.selector) {
			low := strings.ToLower(strings.TrimSpace(sel))
			if strings.Contains(low, ":not(:focus-visible)") {
				continue
			}
			if strings.Contains(low, ":focus-visible") {
				isFocusRule = true
				isFocusVisible = true
				focusSpec = selectorSpecificity(sel)
				allLandmarks = false
				break
			}
			if strings.Contains(low, ":focus") && !strings.Contains(low, ":focus-within") {
				isFocusRule = true
				focusSpec = selectorSpecificity(sel)
				if !cssLandmarkSelRE.MatchString(low) {
					allLandmarks = false
				}
			}
		}
		if !isFocusRule {
			continue
		}
		// Programmatic focus targets (e.g. main:focus { outline: none; } for
		// skip-link destinations) are valid when :focus-visible retains outline.
		if !isFocusVisible && allLandmarks && hasGlobalVisibleOutline {
			continue
		}
		ev := lineTextAt(linesByFile, r.file, outlineDecl.line)
		if ev == "" {
			continue
		}
		isVisibleValue := func(d cssDecl, ok bool) bool {
			if !ok {
				return false
			}
			v := strings.ToLower(stripCSSImportant(d.val))
			return v != "" && v != "none" && v != "0" && v != "0px" && v != "transparent"
		}
		shDecl, hasShadowRaw := r.decl("box-shadow")
		hasVisibleShadow := isVisibleValue(shDecl, hasShadowRaw)
		hasVisibleBorder := isVisibleValue(r.decl("border")) || isVisibleValue(r.decl("border-color"))
		hasVisibleBg := isVisibleValue(r.decl("background")) || isVisibleValue(r.decl("background-color"))
		if !hasVisibleShadow && !hasVisibleBorder && !hasVisibleBg {
			findings = append(findings, ReviewFinding{
				Severity: "medium",
				File:     r.file,
				Line:     outlineDecl.line,
				Title:    "Focus indicator outline removed without a visible replacement",
				Evidence: ev,
			})
			continue
		}
		if !hasVisibleShadow {
			continue
		}
		// Look for a later equal-or-higher-specificity resting interactive rule
		// setting box-shadow (including box-shadow: none) without its own
		// :focus-visible / :focus rule.
		for _, later := range rules {
			if later.order <= r.order {
				continue
			}
			shDecl, ok := later.decl("box-shadow")
			if !ok {
				continue
			}
			shVal := strings.ToLower(stripCSSImportant(shDecl.val))
			if shVal == "inherit" || shVal == "unset" || shVal == "revert" {
				continue
			}
			cursorDecl, hasCursor := later.decl("cursor")
			isPointer := hasCursor && strings.Contains(strings.ToLower(cursorDecl.val), "pointer")
			for _, sel := range splitSelectors(later.selector) {
				low := strings.ToLower(strings.TrimSpace(sel))
				// Only resting selectors (not :hover, :active, :focus, :disabled, ::before).
				if strings.Contains(low, ":") {
					continue
				}
				if hasExplicitFocus[low] {
					continue
				}
				if !isPointer && !cssInteractiveRE.MatchString(low) {
					continue
				}
				if !specificityGTE(selectorSpecificity(sel), focusSpec) {
					continue
				}
				findings = append(findings, ReviewFinding{
					Severity: "medium",
					File:     r.file,
					Line:     outlineDecl.line,
					Title:    fmt.Sprintf("Focus-visible outline removed and box-shadow focus ring is overwritten by %s (%s:%d)", sel, path.Base(later.file), shDecl.line),
					Evidence: ev,
				})
				goto nextFocusRule
			}
		}
	nextFocusRule:
	}
	return findings
}

// Check 2: author-level display on button/interactive classes overrides the UA
// [hidden] { display: none; } rule unless a global [hidden] { display: none !important; }
// rule is present.
func checkHiddenAttrDisplayOverride(rules, contextRules []cssRule, contents, contextFiles []ReviewContentItem, linesByFile map[string][]string) []ReviewFinding {
	for _, r := range append(append([]cssRule(nil), rules...), contextRules...) {
		if r.inMaxWidthMedia || r.mediaCond != "" {
			continue
		}
		for _, sel := range splitSelectors(r.selector) {
			low := strings.ToLower(strings.TrimSpace(sel))
			if low == "[hidden]" || low == "*[hidden]" {
				if disp, ok := r.decl("display"); ok {
					v := strings.ToLower(disp.val)
					if strings.Contains(v, "none") && strings.Contains(v, "!important") {
						return nil
					}
				}
			}
		}
	}

	// Only fire when reviewing a stylesheet system (multiple CSS files or a base/reset
	// stylesheet) OR when reviewed/context code actually uses the HTML hidden attribute.
	cssFiles := make(map[string]bool)
	hasBaseSheet := false
	for _, r := range rules {
		cssFiles[r.file] = true
		if stylesheetCascadeRank(r.file) <= 2 {
			hasBaseSheet = true
		}
	}
	hasHiddenUsage := false
	for _, item := range append(append([]ReviewContentItem(nil), contents...), contextFiles...) {
		if !isCSSPath(item.Path) && cssHiddenUsageRE.MatchString(item.Content) {
			hasHiddenUsage = true
			break
		}
	}
	if len(cssFiles) < 2 && !hasBaseSheet && !hasHiddenUsage {
		return nil
	}

	for _, r := range rules {
		if r.inMaxWidthMedia {
			continue
		}
		disp, ok := r.decl("display")
		if !ok {
			continue
		}
		dv := strings.ToLower(stripCSSImportant(disp.val))
		switch dv {
		case "flex", "inline-flex", "grid", "inline-grid", "block", "inline-block", "inline":
		default:
			continue
		}
		matchedBtn := false
		for _, sel := range splitSelectors(r.selector) {
			low := strings.ToLower(sel)
			if strings.Contains(low, "::") || strings.Contains(low, "[hidden]") || strings.Contains(low, ":not([hidden])") {
				continue
			}
			if cssButtonSelRE.MatchString(low) {
				matchedBtn = true
				break
			}
		}
		if !matchedBtn {
			continue
		}
		ev := lineTextAt(linesByFile, r.file, disp.line)
		if ev == "" {
			continue
		}
		return []ReviewFinding{{
			Severity: "medium",
			File:     r.file,
			Line:     disp.line,
			Title:    "Author display rule on button selector overrides HTML [hidden] without a global [hidden] { display: none !important; } rule",
			Evidence: ev,
		}}
	}
	return nil
}

// Check 3: WCAG AA contrast check on CSS foreground/background color pairs.
func checkWCAGContrast(rulesByFile map[string][]cssRule, vars map[string]string, themeBG rgbColor, themeBGName string, linesByFile map[string][]string) []ReviewFinding {
	type lowContrastHit struct {
		file      string
		line      int
		selector  string
		ratio     float64
		threshold float64
		fgDesc    string
		bgDesc    string
		evidence  string
		explicit  bool
	}

	var findings []ReviewFinding
	files := make([]string, 0, len(rulesByFile))
	for f := range rulesByFile {
		files = append(files, f)
	}
	sort.Strings(files)

	for _, file := range files {
		fileRules := rulesByFile[file]
		// Group surface-inherited hits by (fgVal) within each file so a single
		// low-contrast token produces one crisp finding listing all affected lines.
		grouped := make(map[string][]lowContrastHit)
		groupOrder := []string{}
		for _, r := range fileRules {
			if isExcludedFromContrast(r.selector) {
				continue
			}
			colDecl, hasColor := r.decl("color")
			if !hasColor {
				continue
			}
			lowVal := strings.ToLower(colDecl.val)
			if strings.Contains(lowVal, "disabled") || strings.Contains(lowVal, "placeholder") {
				continue
			}
			fg, ok := parseColor(colDecl.val, vars)
			if !ok {
				continue
			}
			bg := themeBG
			bgDesc := themeBGName
			explicitBG := false
			if bgDecl, ok := r.lastBackgroundDecl(); ok {
				if parsed, ok := parseColor(bgDecl.val, vars); ok {
					if parsed.a < 0.999 {
						if themeBGName == "" {
							continue
						}
						bg = compositeOver(parsed, themeBG)
						bgDesc = formatHex(bg)
						explicitBG = true
					} else {
						bg = parsed
						bgDesc = formatHex(bg)
						explicitBG = true
					}
				} else {
					// Explicit background (e.g. gradient or image) cannot be evaluated
					// as a flat color; do not fall back to theme surface and false-positive.
					continue
				}
			}
			if bgDesc == "" {
				continue
			}
			if fg.a < 0.999 {
				fg = compositeOver(fg, bg)
			}
			threshold := 4.5
			if isLargeTextRule(r) {
				threshold = 3.0
			}
			ratio := wcagContrastRatio(fg, bg)
			if ratio >= threshold {
				continue
			}
			ev := lineTextAt(linesByFile, file, colDecl.line)
			if ev == "" {
				continue
			}
			hit := lowContrastHit{
				file:      file,
				line:      colDecl.line,
				selector:  strings.TrimSpace(r.selector),
				ratio:     ratio,
				threshold: threshold,
				fgDesc:    formatHex(fg),
				bgDesc:    bgDesc,
				evidence:  ev,
				explicit:  explicitBG,
			}
			if explicitBG {
				sev := "low"
				if ratio < 3.0 {
					sev = "medium"
				}
				findings = append(findings, ReviewFinding{
					Severity: sev,
					File:     hit.file,
					Line:     hit.line,
					Title:    fmt.Sprintf("WCAG AA text contrast failure (%.2f:1 < %.1f:1) for %s on %s", hit.ratio, hit.threshold, hit.fgDesc, hit.bgDesc),
					Evidence: hit.evidence,
				})
				continue
			}
			key := strings.TrimSpace(colDecl.val)
			if _, exists := grouped[key]; !exists {
				groupOrder = append(groupOrder, key)
			}
			grouped[key] = append(grouped[key], hit)
		}
		for _, key := range groupOrder {
			hits := grouped[key]
			first := hits[0]
			sev := "low"
			if first.ratio < 3.0 {
				sev = "medium"
			}
			extra := ""
			if len(hits) > 1 {
				extraLines := make([]string, 0, min(len(hits)-1, 4))
				for _, h := range hits[1:min(len(hits), 5)] {
					extraLines = append(extraLines, strconv.Itoa(h.line))
				}
				extra = fmt.Sprintf(" (also lines %s)", strings.Join(extraLines, ", "))
			}
			findings = append(findings, ReviewFinding{
				Severity: sev,
				File:     first.file,
				Line:     first.line,
				Title:    fmt.Sprintf("WCAG AA text contrast failure (%.2f:1 < %.1f:1) for %s (%s on %s)%s", first.ratio, first.threshold, key, first.fgDesc, first.bgDesc, extra),
				Evidence: first.evidence,
			})
		}
	}
	return findings
}

func isExcludedFromContrast(selector string) bool {
	low := strings.ToLower(selector)
	for _, skip := range []string{"::before", "::after", "::placeholder", ":disabled", "[disabled]", ".disabled", "::-webkit-scrollbar"} {
		if strings.Contains(low, skip) {
			return true
		}
	}
	return false
}

func isLargeTextRule(r cssRule) bool {
	fsDecl, ok := r.decl("font-size")
	if !ok {
		return false
	}
	m := cssFontSizePxRE.FindStringSubmatch(stripCSSImportant(fsDecl.val))
	if m == nil {
		return false
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return false
	}
	px := n
	if strings.ToLower(m[2]) == "rem" || strings.ToLower(m[2]) == "em" {
		px = n * 16.0
	}
	if px >= 24.0 {
		return true
	}
	if fwDecl, ok := r.decl("font-weight"); ok {
		fw := strings.ToLower(stripCSSImportant(fwDecl.val))
		if fw == "bold" || fw == "700" || fw == "800" || fw == "900" {
			return px >= 18.66
		}
	}
	return false
}

// Check 3c: Cross-file CSS custom-property consumer contrast check.
// Scans reviewed and read-only context files (.ts/.tsx/.js/.jsx/.html/.css) for
// CSS blocks pairing background/background-color: var(--prop) with an explicit
// foreground color (e.g. #fff / white / #000) where --prop is defined in a
// reviewed .css file and yields severe contrast failure (< 3.0:1), unless a
// reviewed .css rule overrides the same consumer class with a passing color.
func checkCrossFileVarConsumerContrast(
	reviewedRules []cssRule,
	vars map[string]string,
	varDefs map[string]cssVarDef,
	contents []ReviewContentItem,
	contextFiles []ReviewContentItem,
	linesByFile map[string][]string,
) []ReviewFinding {
	// Map reviewed class+state overrides that explicitly set color, so fixed
	// overrides suppress the finding cleanly.
	reviewedColorOverrides := make(map[string]bool)
	for _, r := range reviewedRules {
		if _, hasColor := r.decl("color"); !hasColor {
			continue
		}
		for _, sel := range splitSelectors(r.selector) {
			for _, cls := range cssClassTokenRE.FindAllString(sel, -1) {
				reviewedColorOverrides[strings.ToLower(cls)] = true
			}
		}
	}

	// Only report custom properties whose definition lives in one of the reviewed CSS files.
	reviewedFileSet := make(map[string]bool, len(linesByFile))
	for f := range linesByFile {
		reviewedFileSet[f] = true
	}

	reportedVar := make(map[string]bool)
	var findings []ReviewFinding

	allSources := make([]ReviewContentItem, 0, len(contents)+len(contextFiles))
	allSources = append(allSources, contextFiles...)
	allSources = append(allSources, contents...)

	for _, item := range allSources {
		if isCSSPath(item.Path) || strings.TrimSpace(item.Content) == "" {
			continue
		}
		if !cssVarCallRE.MatchString(item.Content) {
			continue
		}
		order := 0
		embedded := parseEmbeddedCSSBlocks(item.Path, item.Content, &order)
		for _, r := range embedded {
			if isExcludedFromContrast(r.selector) {
				continue
			}
			colDecl, hasColor := r.decl("color")
			if !hasColor {
				continue
			}
			bgDecl, hasBG := r.lastBackgroundDecl()
			if !hasBG || !cssVarCallRE.MatchString(bgDecl.val) {
				continue
			}
			m := cssVarCallRE.FindStringSubmatch(bgDecl.val)
			if m == nil {
				continue
			}
			varName := m[1]
			def, hasDef := varDefs[varName]
			if !hasDef || !reviewedFileSet[def.file] || reportedVar[varName] {
				continue
			}
			// Check if a reviewed CSS rule already overrides the consumer class's color.
			classes := cssClassTokenRE.FindAllString(r.selector, -1)
			if len(classes) > 0 {
				allOverridden := true
				for _, cls := range classes {
					if !reviewedColorOverrides[strings.ToLower(cls)] {
						allOverridden = false
						break
					}
				}
				if allOverridden {
					continue
				}
			}
			fg, okFG := parseColor(colDecl.val, vars)
			bg, okBG := parseColor(bgDecl.val, vars)
			if !okFG || !okBG || fg.a < 0.9 || bg.a < 0.9 {
				continue
			}
			ratio := wcagContrastRatio(fg, bg)
			if ratio >= 3.0 {
				continue
			}
			ev := lineTextAt(linesByFile, def.file, def.line)
			if ev == "" || !strings.Contains(ev, varName) {
				continue
			}
			reportedVar[varName] = true
			findings = append(findings, ReviewFinding{
				Severity: "high",
				File:     def.file,
				Line:     def.line,
				Title:    fmt.Sprintf("Custom property %s (%s) breaks contrast (%.2f:1 < 3.0:1) against %s in consumer %s:%d (%s)", varName, formatHex(bg), ratio, formatHex(fg), path.Base(item.Path), r.selectorLine, strings.TrimSpace(r.selector)),
				Evidence: ev,
			})
		}
	}
	return findings
}

var embeddedStyleChunkRE = regexp.MustCompile("(?s)`([^`]*var\\(\\s*--[^`]*)`|<style[^>]*>([^<]*var\\(\\s*--[^<]*)</style>")

func parseEmbeddedCSSBlocks(file, content string, order *int) []cssRule {
	lineStarts := computeLineStarts(content)
	var out []cssRule
	for _, idx := range embeddedStyleChunkRE.FindAllStringSubmatchIndex(content, -1) {
		var blockStart, blockEnd int
		if idx[2] >= 0 {
			blockStart, blockEnd = idx[2], idx[3]
		} else if idx[4] >= 0 {
			blockStart, blockEnd = idx[4], idx[5]
		} else {
			continue
		}
		chunk := content[blockStart:blockEnd]
		baseLine := offsetToLine(lineStarts, blockStart) - 1
		parsed := parseCSSRules(file, chunk, order)
		for i := range parsed {
			parsed[i].selectorLine += baseLine
			for j := range parsed[i].decls {
				parsed[i].decls[j].line += baseLine
			}
		}
		out = append(out, parsed...)
	}
	return out
}

// Check 4: Mobile menu / drawer open-state rule (.is-open / .open / etc.)
// declared outside @media (max-width: ...) while the stylesheet hides a menu
// toggle button at desktop and shows it only inside @media (max-width: ...).
func checkResponsiveOpenStateLeak(rulesByFile map[string][]cssRule, linesByFile map[string][]string) []ReviewFinding {
	var findings []ReviewFinding
	files := make([]string, 0, len(rulesByFile))
	for f := range rulesByFile {
		files = append(files, f)
	}
	sort.Strings(files)

	for _, file := range files {
		rules := rulesByFile[file]
		// Track top-level display: none selectors and selectors shown inside @media (max-width: ...).
		topHidden := make(map[string]bool)
		mediaShown := make(map[string]bool)
		for _, r := range rules {
			disp, ok := r.decl("display")
			if !ok {
				continue
			}
			dv := strings.ToLower(stripCSSImportant(disp.val))
			for _, sel := range splitSelectors(r.selector) {
				norm := strings.ToLower(strings.TrimSpace(sel))
				if !r.inMaxWidthMedia && dv == "none" {
					topHidden[norm] = true
				}
				if r.inMaxWidthMedia && dv != "none" {
					mediaShown[norm] = true
				}
			}
		}
		// Require a responsive menu toggle button (hidden at desktop, shown inside max-width media query).
		hasResponsiveToggle := false
		for sel := range mediaShown {
			if topHidden[sel] && cssToggleBtnRE.MatchString(sel) {
				hasResponsiveToggle = true
				break
			}
		}
		if !hasResponsiveToggle {
			continue
		}

		for _, r := range rules {
			if r.inMaxWidthMedia {
				continue
			}
			disp, ok := r.decl("display")
			if !ok {
				continue
			}
			dv := strings.ToLower(stripCSSImportant(disp.val))
			switch dv {
			case "grid", "flex", "inline-flex", "block", "inline-block":
			default:
				continue
			}
			for _, sel := range splitSelectors(r.selector) {
				low := strings.ToLower(strings.TrimSpace(sel))
				base, hasOpen := stripOpenStateModifier(low)
				if !hasOpen || !cssMobileMenuRE.MatchString(low) {
					continue
				}
				if !topHidden[base] {
					continue
				}
				ev := lineTextAt(linesByFile, file, r.selectorLine)
				if ev == "" {
					ev = lineTextAt(linesByFile, file, disp.line)
				}
				if ev == "" {
					continue
				}
				findings = append(findings, ReviewFinding{
					Severity: "medium",
					File:     file,
					Line:     r.selectorLine,
					Title:    fmt.Sprintf("Mobile menu open-state rule (%s) is outside @media (max-width: ...) and stays visible when viewport widens past the breakpoint", strings.TrimSpace(sel)),
					Evidence: ev,
				})
				break
			}
		}
	}
	return findings
}

// mergeDeterministicFindings appends citation-verified deterministic findings
// into an AI findings slice without duplicating issues already reported on the
// same file and line (within +/-1 line for the same general area).
func mergeDeterministicFindings(aiFindings, detFindings []ReviewFinding) []ReviewFinding {
	if len(detFindings) == 0 {
		return aiFindings
	}
	out := make([]ReviewFinding, 0, len(aiFindings)+len(detFindings))
	out = append(out, aiFindings...)
	for _, df := range detFindings {
		duplicate := false
		normDetTitle := normalizeChunkTitle(df.Title)
		for _, af := range out {
			if af.File != df.File {
				continue
			}
			lineDelta := af.Line - df.Line
			if lineDelta < 0 {
				lineDelta = -lineDelta
			}
			if lineDelta == 0 {
				// Same exact file and line: avoid double-reporting the same defect.
				duplicate = true
				break
			}
			if lineDelta <= 2 && normalizeChunkTitle(af.Title) == normDetTitle {
				duplicate = true
				break
			}
		}
		if !duplicate {
			out = append(out, df)
		}
	}
	return out
}

func severityRank(severity string) int {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return 0
	case "high", "major":
		return 1
	case "medium", "minor":
		return 2
	case "low", "trivial":
		return 3
	case "info", "nitpick":
		return 4
	default:
		return 5
	}
}

func sortFindingsBySeverity(findings []ReviewFinding) []ReviewFinding {
	if len(findings) <= 1 {
		return findings
	}
	sorted := make([]ReviewFinding, len(findings))
	copy(sorted, findings)
	sort.SliceStable(sorted, func(i, j int) bool {
		ri, rj := severityRank(sorted[i].Severity), severityRank(sorted[j].Severity)
		if ri != rj {
			return ri < rj
		}
		if sorted[i].File != sorted[j].File {
			return sorted[i].File < sorted[j].File
		}
		if sorted[i].Line != sorted[j].Line {
			return sorted[i].Line < sorted[j].Line
		}
		return sorted[i].Title < sorted[j].Title
	})
	return sorted
}
