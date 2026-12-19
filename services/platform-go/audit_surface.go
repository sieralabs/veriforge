package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Audit exposure levels ordered from highest to lowest risk:
// unauthenticated > authenticated > admin (> unknown).
const (
	AuditExposureUnauthenticated = "unauthenticated"
	AuditExposureAuthenticated   = "authenticated"
	AuditExposureAdmin           = "admin"
	AuditExposureUnknown         = "unknown"
)

// AuditSurfaceEntry describes one deterministically discovered entry point,
// route, handler, shortcode, or auth flow in an audited codebase.
type AuditSurfaceEntry struct {
	Kind             string   `json:"kind"`
	Ecosystem        string   `json:"ecosystem"`
	File             string   `json:"file"`
	Line             int      `json:"line"`
	Symbol           string   `json:"symbol"`
	Handler          string   `json:"handler,omitempty"`
	Exposure         string   `json:"exposure"`
	CapabilityChecks []string `json:"capability_checks,omitempty"`
	NonceChecks      []string `json:"nonce_checks,omitempty"`
	AuthGuards       []string `json:"auth_guards,omitempty"`
	MissingGuards    []string `json:"missing_guards,omitempty"`
	EvidenceSnippet  string   `json:"evidence_snippet"`
}

// AuditAccessControlHit records a single capability check, nonce check, or
// auth guard found in the codebase.
type AuditAccessControlHit struct {
	Kind       string `json:"kind"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Expression string `json:"expression"`
}

// AuditAccessControl summarizes the access-control checks discovered across
// the audited bundle.
type AuditAccessControl struct {
	CapabilityChecks []AuditAccessControlHit `json:"capability_checks"`
	NonceChecks      []AuditAccessControlHit `json:"nonce_checks"`
	AuthGuards       []AuditAccessControlHit `json:"auth_guards"`
}

// AuditSurfaceSummary aggregates counts over the deterministic surface map.
type AuditSurfaceSummary struct {
	TotalEntryPoints     int `json:"total_entry_points"`
	UnauthenticatedCount int `json:"unauthenticated_count"`
	AuthenticatedCount   int `json:"authenticated_count"`
	AdminCount           int `json:"admin_count"`
	UnknownExposureCount int `json:"unknown_exposure_count"`
	UnguardedEntryPoints int `json:"unguarded_entry_points"`
	CapabilityCheckCount int `json:"capability_check_count"`
	NonceCheckCount      int `json:"nonce_check_count"`
	AuthGuardCount       int `json:"auth_guard_count"`
}

// AuditSurfaceMap is the deterministic first-stage map of a codebase's attack
// surface before and alongside AI review.
type AuditSurfaceMap struct {
	EcosystemsDetected []string            `json:"ecosystems_detected"`
	FilesScanned       int                 `json:"files_scanned"`
	EntryPoints        []AuditSurfaceEntry `json:"entry_points"`
	AccessControl      AuditAccessControl  `json:"access_control"`
	Summary            AuditSurfaceSummary `json:"summary"`
}

// deterministicAuditFinding is a high-confidence finding emitted by the
// deterministic audit pass with an exact verified line snippet.
type deterministicAuditFinding struct {
	Severity     string
	File         string
	Line         int
	Category     string
	Exposure     string
	Title        string
	Evidence     string
	SurfaceEntry string
}

const (
	maxSurfaceEntryPoints       = 250
	maxAccessControlHitsPerKind = 250
	maxIndexedPHPFunctions      = 2000
	maxSurfaceSnippetChars      = 240
	maxAuditDiffContextChars    = 16384
)

var (
	// WordPress / PHP entry points and access control patterns.
	wpAddActionHookRe      = regexp.MustCompile(`add_action\s*\(\s*['"](wp_ajax_nopriv_|wp_ajax_|admin_post_nopriv_|admin_post_)([A-Za-z0-9_.:-]+)['"]\s*,\s*(.+)$`)
	wpRegisterRestRouteRe  = regexp.MustCompile(`register_rest_route\s*\(\s*([^,\)]+)\s*,\s*([^,\)]+)`)
	wpAddShortcodeRe       = regexp.MustCompile(`add_shortcode\s*\(\s*['"]([A-Za-z0-9_.:-]+)['"]\s*,\s*(.+)$`)
	wpCapabilityCheckRe    = regexp.MustCompile(`\b(current_user_can|user_can|is_super_admin)\s*\(([^)]{0,120})\)`)
	wpNonceCheckRe         = regexp.MustCompile(`\b(wp_verify_nonce|check_ajax_referer|check_admin_referer)\s*\(([^)]{0,160})\)`)
	wpAuthFlowRe           = regexp.MustCompile(`\b(wp_authenticate|wp_set_auth_cookie|wp_signon|is_user_logged_in)\s*\(`)
	wpIsAdminCheckRe       = regexp.MustCompile(`\bis_admin\s*\(\s*\)`)
	wpPermissionCallbackRe = regexp.MustCompile(`['"]permission_callback['"]\s*=>\s*([^\n]+)`)
	wpRestCallbackRe       = regexp.MustCompile(`['"]callback['"]\s*=>\s*([^\n]+)`)
	wpRestMutatingMethodRe = regexp.MustCompile(`(?i)(?:WP_REST_Server::(?:CREATABLE|EDITABLE|DELETABLE|ALLMETHODS)|['"](?:POST|PUT|PATCH|DELETE)['"])`)
	phpFunctionDefRe       = regexp.MustCompile(`(?i)\bfunction\s+&?\s*([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	phpCallbackStringRe    = regexp.MustCompile(`['"]([A-Za-z_][A-Za-z0-9_]*)['"]\s*(?:\]|$|\))`)
	phpSuperglobalRe       = regexp.MustCompile(`\$_(?:GET|POST|REQUEST|COOKIE|FILES)\b`)
	phpWPStateChangeRe     = regexp.MustCompile(`\b(update_option|delete_option|add_option|wp_delete_post|wp_insert_post|wp_update_post|wp_delete_user|wp_insert_user|wp_update_user|update_user_meta|delete_user_meta|file_put_contents|unlink)\s*\(|\$wpdb->(?:query|delete|update|insert|replace)\s*\(`)

	// Conservative PHP dangerous sinks (high-signal only).
	phpWpdbSQLSinkRe     = regexp.MustCompile(`\$wpdb->(?:query|get_results|get_var|get_row|get_col)\s*\(`)
	phpWpdbPrepareRe     = regexp.MustCompile(`\$wpdb->prepare\s*\(`)
	phpVarInterpRe       = regexp.MustCompile(`(?:\$[A-Za-z_][A-Za-z0-9_]*(?:\[[^\]]+\])?|\$_(?:GET|POST|REQUEST|COOKIE))`)
	phpExecSinkRe        = regexp.MustCompile(`\b(?:exec|shell_exec|system|passthru|popen|proc_open)\s*\(`)
	phpShellEscapeRe     = regexp.MustCompile(`\b(?:escapeshellarg|escapeshellcmd)\s*\(`)
	phpUnserializeSinkRe = regexp.MustCompile(`\bunserialize\s*\(`)
	phpAllowedClassesRe  = regexp.MustCompile(`['"]allowed_classes['"]\s*=>\s*false`)
	phpEvalSinkRe        = regexp.MustCompile(`\beval\s*\(`)
	phpFileIncludeSinkRe = regexp.MustCompile(`\b(?:include|include_once|require|require_once)\s*\(?[^;]*\$_(?:GET|POST|REQUEST|COOKIE)`)
	phpFileWriteSinkRe   = regexp.MustCompile(`\b(?:file_get_contents|readfile|file_put_contents|unlink)\s*\([^;]*\$_(?:GET|POST|REQUEST|COOKIE)`)
	phpPathSafeRe        = regexp.MustCompile(`\b(?:basename|realpath|sanitize_file_name)\s*\(`)
	phpEchoSuperglobalRe = regexp.MustCompile(`\b(?:echo|print)\b[^;]*\$_(?:GET|POST|REQUEST)\b`)
	phpEscapeOutputRe    = regexp.MustCompile(`\b(?:esc_html|esc_attr|esc_url|esc_textarea|esc_js|wp_kses|wp_kses_post|htmlspecialchars|htmlentities|intval|absint|floatval|sanitize_text_field|wp_json_encode|json_encode)\s*\(`)

	// Go HTTP routes and auth guards.
	goRouteRe     = regexp.MustCompile(`\.(?:HandleFunc|Handle|GET|POST|PUT|DELETE|PATCH|Get|Post|Put|Delete|Patch)\s*\(\s*"([^"]+)"`)
	goAuthGuardRe = regexp.MustCompile(`\b(Authenticate|Authorize|RequireAuth|requireAuth|requireAuthorization|requireSession|authenticatePersonalAPIKey|VerifyToken|CheckPermission)\s*\(`)

	// TypeScript / JavaScript HTTP routes and auth guards.
	jsRouteRe       = regexp.MustCompile(`\b(?:app|router|server|fastify|api|hono)\.(get|post|put|delete|patch|all)\s*\(\s*['"\x60]([^'"\x60]+)['"\x60]`)
	jsNextHandlerRe = regexp.MustCompile(`\bexport\s+(?:async\s+)?function\s+(GET|POST|PUT|DELETE|PATCH)\s*\(`)
	jsAuthGuardRe   = regexp.MustCompile(`\b(requireAuth|authenticate|verifyToken|verifyJWT|getSession|getServerSession|isAdmin|hasRole|checkPermission|authMiddleware)\b`)

	// Python HTTP routes and auth guards.
	pyRouteDecoratorRe = regexp.MustCompile(`^\s*@(?:[A-Za-z_][A-Za-z0-9_]*)\.(route|get|post|put|delete|patch)\s*\(\s*['"]([^'"]+)['"]`)
	pyDjangoPathRe     = regexp.MustCompile(`\b(?:re_path|path)\s*\(\s*r?['"]([^'"]+)['"]\s*,\s*([A-Za-z0-9_.]+)`)
	pyAuthGuardRe      = regexp.MustCompile(`@(?:login_required|permission_required|user_passes_test|admin_required|auth_required)|Depends\s*\([^)]*(?:user|auth|admin|perm)[^)]*\)|\b(?:is_authenticated|is_staff|is_superuser|require_auth|verify_token)\b`)

	// Rust HTTP routes and auth guards.
	rustAttrRouteRe = regexp.MustCompile(`^\s*#\[(?:actix_web::)?(get|post|put|delete|patch)\s*\(\s*"([^"]+)"`)
	rustAxumRouteRe = regexp.MustCompile(`\.(?:route|service)\s*\(\s*"([^"]+)"`)
	rustAuthGuardRe = regexp.MustCompile(`\b(AuthUser|AdminUser|AuthenticatedUser|Claims|require_auth|verify_token|Bearer|check_permission)\b`)

	// Admin capability names in WordPress.
	wpAdminCapsRe   = regexp.MustCompile(`(?i)\b(manage_options|activate_plugins|edit_plugins|install_plugins|delete_plugins|manage_network|update_core|delete_users|create_users|edit_themes|install_themes|administrator|is_super_admin)\b`)
	phpReturnTrueRe = regexp.MustCompile(`(?i)\breturn\s+true\b`)
)

type phpFunctionInfo struct {
	name           string
	file           string
	startLine      int
	endLine        int
	capChecks      []string
	nonceChecks    []string
	hasAuthFlow    bool
	hasIsAdmin     bool
	hasAdminCap    bool
	hasStateChange bool
	hasReturnTrue  bool
}

func auditEcosystemForFile(path, content string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".php", ".phtml", ".inc":
		if looksLikeWordPressPHP(content) {
			return "wordpress"
		}
		return "php"
	case ".go":
		return "go"
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".py":
		return "python"
	case ".rs":
		return "rust"
	default:
		return ""
	}
}

func looksLikeWordPressPHP(content string) bool {
	for _, marker := range []string{
		"wp_ajax_", "register_rest_route", "add_action(", "add_filter(", "add_shortcode(",
		"current_user_can(", "wp_verify_nonce(", "check_ajax_referer(", "admin_post_",
		"Plugin Name:", "$wpdb", "ABSPATH",
	} {
		if strings.Contains(content, marker) {
			return true
		}
	}
	return false
}

func truncateUTF8Runes(s string, maxRunes int, ellipsis string) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	ellRunes := utf8.RuneCountInString(ellipsis)
	keep := maxRunes - ellRunes
	if keep < 0 {
		keep = 0
	}
	count := 0
	for idx := range s {
		if count == keep {
			return s[:idx] + ellipsis
		}
		count++
	}
	return s
}

func sanitizeSurfaceSnippet(line string) string {
	trimmed := strings.TrimSpace(line)
	redacted := redactSecretsInText(trimmed)
	return truncateUTF8Runes(redacted, maxSurfaceSnippetChars, "...")
}

func extractPHPHandlerName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip trailing priority/accepted_args and closing call syntax on the line.
	if idx := strings.Index(s, ");"); idx != -1 {
		s = s[:idx]
	}
	// Match array($this, 'handler') or [$this, 'handler'] or [MyClass::class, 'handler'] or 'handler'
	matches := phpCallbackStringRe.FindAllStringSubmatch(s, -1)
	if len(matches) > 0 {
		return matches[len(matches)-1][1]
	}
	s = strings.Trim(s, "'\"()[] ,;")
	if strings.Contains(s, "::") {
		parts := strings.Split(s, "::")
		return strings.TrimSpace(parts[len(parts)-1])
	}
	return ""
}

// stripPHPCommentsAndStringsForBraceScan removes PHP line/block comment text
// and replaces quoted string contents with spaces while carrying block-comment
// and quote state across lines, so brace counting and capability/nonce regexes
// ignore commented code and multiline string-literal braces.
func stripPHPCommentsAndStringsForBraceScan(line string, inBlockComment bool, quote byte) (codeOnly string, codeWithStrings string, nextInBlock bool, nextQuote byte) {
	var bare strings.Builder
	var withStr strings.Builder
	bare.Grow(len(line))
	withStr.Grow(len(line))
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inBlockComment {
			if ch == '*' && i+1 < len(line) && line[i+1] == '/' {
				inBlockComment = false
				bare.WriteByte(' ')
				withStr.WriteByte(' ')
				i++
			}
			continue
		}
		if quote != 0 {
			withStr.WriteByte(ch)
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
			break
		}
		if ch == '#' {
			break
		}
		if ch == '/' && i+1 < len(line) && line[i+1] == '*' {
			inBlockComment = true
			i++
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			withStr.WriteByte(ch)
			bare.WriteByte(' ')
			continue
		}
		bare.WriteByte(ch)
		withStr.WriteByte(ch)
	}
	return bare.String(), withStr.String(), inBlockComment, quote
}

func indexPHPFunctions(files []ReviewContentItem) map[string][]phpFunctionInfo {
	index := make(map[string][]phpFunctionInfo)
	indexedTotal := 0
	for _, f := range files {
		if indexedTotal >= maxIndexedPHPFunctions {
			break
		}
		ext := strings.ToLower(filepath.Ext(f.Path))
		if ext != ".php" && ext != ".phtml" && ext != ".inc" {
			continue
		}
		lines := strings.Split(f.Content, "\n")
		for i := 0; i < len(lines) && indexedTotal < maxIndexedPHPFunctions; i++ {
			m := phpFunctionDefRe.FindStringSubmatch(lines[i])
			if m == nil {
				continue
			}
			name := m[1]
			start := i
			end := i
			depth := 0
			sawBrace := false
			inBlock := false
			var quote byte
			limit := i + 160
			if limit > len(lines) {
				limit = len(lines)
			}
			var info phpFunctionInfo
			info.name = name
			info.file = f.Path
			info.startLine = start + 1
			capSeen := make(map[string]bool)
			nonceSeen := make(map[string]bool)
			for j := i; j < limit; j++ {
				bareCode, activeCode, nextBlock, nextQuote := stripPHPCommentsAndStringsForBraceScan(lines[j], inBlock, quote)
				inBlock = nextBlock
				quote = nextQuote
				for _, ch := range bareCode {
					if ch == '{' {
						depth++
						sawBrace = true
					} else if ch == '}' {
						depth--
					}
				}
				if strings.TrimSpace(activeCode) != "" {
					if len(info.capChecks) < 5 {
						for _, hit := range wpCapabilityCheckRe.FindAllString(activeCode, -1) {
							cleaned := sanitizeSurfaceSnippet(hit)
							if cleaned != "" && !capSeen[cleaned] && len(info.capChecks) < 5 {
								capSeen[cleaned] = true
								info.capChecks = append(info.capChecks, cleaned)
							}
						}
					}
					if len(info.nonceChecks) < 5 {
						for _, hit := range wpNonceCheckRe.FindAllString(activeCode, -1) {
							cleaned := sanitizeSurfaceSnippet(hit)
							if cleaned != "" && !nonceSeen[cleaned] && len(info.nonceChecks) < 5 {
								nonceSeen[cleaned] = true
								info.nonceChecks = append(info.nonceChecks, cleaned)
							}
						}
					}
					if !info.hasAuthFlow && wpAuthFlowRe.MatchString(activeCode) {
						info.hasAuthFlow = true
					}
					if !info.hasIsAdmin && wpIsAdminCheckRe.MatchString(activeCode) {
						info.hasIsAdmin = true
					}
					if !info.hasAdminCap && wpAdminCapsRe.MatchString(activeCode) {
						info.hasAdminCap = true
					}
					if !info.hasStateChange && phpWPStateChangeRe.MatchString(activeCode) {
						info.hasStateChange = true
					}
					if !info.hasReturnTrue && phpReturnTrueRe.MatchString(activeCode) {
						info.hasReturnTrue = true
					}
				}
				end = j
				if sawBrace && depth <= 0 {
					break
				}
			}
			info.endLine = end + 1
			index[strings.ToLower(name)] = append(index[strings.ToLower(name)], info)
			indexedTotal++
		}
	}
	return index
}

func findPHPFunction(index map[string][]phpFunctionInfo, name, preferFile string) (phpFunctionInfo, bool) {
	if name == "" {
		return phpFunctionInfo{}, false
	}
	list := index[strings.ToLower(name)]
	if len(list) == 0 {
		return phpFunctionInfo{}, false
	}
	for _, fn := range list {
		if fn.file == preferFile {
			return fn, true
		}
	}
	return list[0], true
}

func extractUniqueMatches(re *regexp.Regexp, text string, limit int) []string {
	matches := re.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		cleaned := sanitizeSurfaceSnippet(m)
		if cleaned == "" || seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		out = append(out, cleaned)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func cleanQuotedArg(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "'\" ")
	return truncateUTF8Runes(s, 120, "")
}

// extractPermissionCallbackExpr extracts the permission_callback value from a
// register_rest_route block, including multi-line anonymous closures and arrow
// functions with multiple parameters.
func extractPermissionCallbackExpr(block string) (string, bool) {
	loc := wpPermissionCallbackRe.FindStringSubmatchIndex(block)
	if loc == nil {
		return "", false
	}
	valStart := loc[2]
	rest := block[valStart:]
	trimmedRest := strings.TrimLeft(rest, " \t\r\n")
	lowerTrimmed := strings.ToLower(trimmedRest)
	if strings.HasPrefix(lowerTrimmed, "function") || strings.HasPrefix(lowerTrimmed, "fn(") || strings.HasPrefix(lowerTrimmed, "fn ") {
		braceDepth := 0
		parenDepth := 0
		sawBrace := false
		for i, ch := range rest {
			switch ch {
			case '(':
				parenDepth++
			case ')':
				if parenDepth > 0 {
					parenDepth--
				}
			case '{':
				braceDepth++
				sawBrace = true
			case '}':
				braceDepth--
				if sawBrace && braceDepth <= 0 {
					return strings.TrimSpace(rest[:i+1]), true
				}
			case ',':
				if !sawBrace && parenDepth == 0 && i > 0 {
					return strings.TrimSpace(rest[:i]), true
				}
			}
		}
		return strings.TrimSpace(rest), true
	}
	return strings.TrimSpace(block[loc[2]:loc[3]]), true
}

// extractBalancedCallBlock slices lines[startIdx:end] up to the closing ')'
// that matches the first '(' of the call, so nested ');' inside closures do
// not prematurely truncate register_rest_route blocks.
func extractBalancedCallBlock(lines []string, startIdx, maxLines int) string {
	end := startIdx + maxLines
	if end > len(lines) {
		end = len(lines)
	}
	raw := strings.Join(lines[startIdx:end], "\n")
	openIdx := strings.IndexByte(raw, '(')
	if openIdx == -1 {
		return raw
	}
	depth := 0
	var quote byte
	escaped := false
	for i := openIdx; i < len(raw); i++ {
		ch := raw[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return raw[:i+1]
			}
		}
	}
	return raw
}

func classifyExposureFromText(defaultExposure, text string, capChecks, authGuards []string) string {
	if wpAdminCapsRe.MatchString(text) {
		return AuditExposureAdmin
	}
	for _, c := range capChecks {
		if wpAdminCapsRe.MatchString(c) {
			return AuditExposureAdmin
		}
	}
	lower := strings.ToLower(text)
	if strings.Contains(lower, "isadmin") || strings.Contains(lower, "admin_required") || strings.Contains(lower, "adminuser") || strings.Contains(lower, "is_superuser") || strings.Contains(lower, "is_staff") || strings.Contains(lower, "roleowner") || strings.Contains(lower, "roleadmin") {
		return AuditExposureAdmin
	}
	if len(capChecks) > 0 || len(authGuards) > 0 {
		if defaultExposure == AuditExposureUnauthenticated {
			return AuditExposureAuthenticated
		}
		return defaultExposure
	}
	return defaultExposure
}

// buildAuditSurfaceMap deterministically maps entry points, auth flows,
// AJAX/REST endpoints, and access-control checks across the bundle.
func buildAuditSurfaceMap(files []ReviewContentItem, requestedEcosystem string) (AuditSurfaceMap, []deterministicAuditFinding) {
	ecosystems := make(map[string]bool)
	if req := strings.ToLower(strings.TrimSpace(requestedEcosystem)); req != "" && req != "auto" && req != "generic" {
		ecosystems[req] = true
	}

	phpFuncs := indexPHPFunctions(files)

	surface := AuditSurfaceMap{
		EcosystemsDetected: []string{},
		FilesScanned:       len(files),
		EntryPoints:        []AuditSurfaceEntry{},
		AccessControl: AuditAccessControl{
			CapabilityChecks: []AuditAccessControlHit{},
			NonceChecks:      []AuditAccessControlHit{},
			AuthGuards:       []AuditAccessControlHit{},
		},
	}
	var detFindings []deterministicAuditFinding
	seenDet := make(map[string]bool)

	addDet := func(f deterministicAuditFinding) {
		if len(detFindings) >= maxAuditFindingsPerResult {
			return
		}
		key := fmt.Sprintf("%s:%d:%s", f.File, f.Line, strings.ToLower(f.Title))
		if seenDet[key] {
			return
		}
		seenDet[key] = true
		f.Title = redactSecretsInText(f.Title)
		f.Evidence = sanitizeSurfaceSnippet(f.Evidence)
		detFindings = append(detFindings, f)
	}

	addEntry := func(e AuditSurfaceEntry) {
		if len(surface.EntryPoints) >= maxSurfaceEntryPoints {
			return
		}
		e.EvidenceSnippet = sanitizeSurfaceSnippet(e.EvidenceSnippet)
		surface.EntryPoints = append(surface.EntryPoints, e)
	}

	addCap := func(file string, line int, expr string) {
		if len(surface.AccessControl.CapabilityChecks) >= maxAccessControlHitsPerKind {
			return
		}
		surface.AccessControl.CapabilityChecks = append(surface.AccessControl.CapabilityChecks, AuditAccessControlHit{
			Kind:       "capability_check",
			File:       file,
			Line:       line,
			Expression: sanitizeSurfaceSnippet(expr),
		})
	}

	addNonce := func(file string, line int, expr string) {
		if len(surface.AccessControl.NonceChecks) >= maxAccessControlHitsPerKind {
			return
		}
		surface.AccessControl.NonceChecks = append(surface.AccessControl.NonceChecks, AuditAccessControlHit{
			Kind:       "nonce_check",
			File:       file,
			Line:       line,
			Expression: sanitizeSurfaceSnippet(expr),
		})
	}

	addGuard := func(kind, file string, line int, expr string) {
		if len(surface.AccessControl.AuthGuards) >= maxAccessControlHitsPerKind {
			return
		}
		surface.AccessControl.AuthGuards = append(surface.AccessControl.AuthGuards, AuditAccessControlHit{
			Kind:       kind,
			File:       file,
			Line:       line,
			Expression: sanitizeSurfaceSnippet(expr),
		})
	}

	// Track per-file highest exposure from entry points so line-level sinks can
	// inherit exposure accurately.
	fileExposure := make(map[string]string)
	setFileExposure := func(path, exp string) {
		if exp == "" {
			return
		}
		cur, exists := fileExposure[path]
		if !exists || auditExposureWeight(exp) > auditExposureWeight(cur) {
			fileExposure[path] = exp
		}
	}

	for _, f := range files {
		eco := auditEcosystemForFile(f.Path, f.Content)
		if eco != "" {
			ecosystems[eco] = true
		}
		lines := strings.Split(f.Content, "\n")

		switch eco {
		case "wordpress", "php":
			for i, line := range lines {
				lineNo := i + 1
				trimmed := strings.TrimSpace(line)
				if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "#") {
					continue
				}

				// Access control checks.
				if m := wpCapabilityCheckRe.FindString(line); m != "" {
					addCap(f.Path, lineNo, m)
				}
				if m := wpNonceCheckRe.FindString(line); m != "" {
					addNonce(f.Path, lineNo, m)
				}
				if m := wpAuthFlowRe.FindString(line); m != "" {
					addGuard("wp_auth_flow", f.Path, lineNo, trimmed)
				}

				// wp_ajax_ / wp_ajax_nopriv_ / admin_post_ / admin_post_nopriv_
				if m := wpAddActionHookRe.FindStringSubmatch(line); m != nil {
					prefix := m[1]
					action := m[2]
					handler := extractPHPHandlerName(m[3])
					kind := strings.TrimSuffix(prefix, "_")
					exposure := AuditExposureAuthenticated
					if strings.HasSuffix(kind, "nopriv") {
						exposure = AuditExposureUnauthenticated
					}
					var capChecks, nonceChecks, authGuards, missingGuards []string
					var fnInfo phpFunctionInfo
					hasFn := false
					if fn, ok := findPHPFunction(phpFuncs, handler, f.Path); ok {
						fnInfo = fn
						hasFn = true
						capChecks = append([]string(nil), fn.capChecks...)
						nonceChecks = append([]string(nil), fn.nonceChecks...)
						if fn.hasAuthFlow {
							authGuards = append(authGuards, "wp_auth_flow")
						}
						if len(nonceChecks) == 0 {
							missingGuards = append(missingGuards, "missing_nonce_check")
						}
						if !strings.HasSuffix(kind, "nopriv") && len(capChecks) == 0 {
							missingGuards = append(missingGuards, "missing_capability_check")
						}
						if fn.hasIsAdmin && len(capChecks) == 0 {
							missingGuards = append(missingGuards, "is_admin_is_not_authorization")
						}
						if !strings.HasSuffix(kind, "nopriv") {
							if fn.hasAdminCap {
								exposure = AuditExposureAdmin
							} else if len(capChecks) > 0 || len(authGuards) > 0 {
								exposure = AuditExposureAuthenticated
							}
						}
					}
					setFileExposure(f.Path, exposure)
					if hasFn {
						setFileExposure(fnInfo.file, exposure)
					}
					addEntry(AuditSurfaceEntry{
						Kind:             kind,
						Ecosystem:        "wordpress",
						File:             f.Path,
						Line:             lineNo,
						Symbol:           prefix + action,
						Handler:          handler,
						Exposure:         exposure,
						CapabilityChecks: capChecks,
						NonceChecks:      nonceChecks,
						AuthGuards:       authGuards,
						MissingGuards:    missingGuards,
						EvidenceSnippet:  line,
					})
					// Emit deterministic finding if handler performs state-changing
					// operations without capability/nonce guards.
					if hasFn && fnInfo.hasStateChange && len(nonceChecks) == 0 && len(capChecks) == 0 {
						sev := "high"
						if exposure == AuditExposureUnauthenticated {
							sev = "critical"
						}
						addDet(deterministicAuditFinding{
							Severity:     sev,
							File:         f.Path,
							Line:         lineNo,
							Category:     "security",
							Exposure:     exposure,
							Title:        fmt.Sprintf("WordPress %s handler '%s' performs state-changing operations without capability or nonce check", kind, action),
							Evidence:     line,
							SurfaceEntry: prefix + action,
						})
					}
				}

				// register_rest_route
				if m := wpRegisterRestRouteRe.FindStringSubmatch(line); m != nil {
					ns := cleanQuotedArg(m[1])
					route := cleanQuotedArg(m[2])
					symbol := strings.TrimRight(ns, "/") + "/" + strings.TrimLeft(route, "/")
					block := extractBalancedCallBlock(lines, i, 45)
					handler := ""
					if cb := wpRestCallbackRe.FindStringSubmatch(block); cb != nil {
						handler = extractPHPHandlerName(cb[1])
					}
					var capChecks, nonceChecks, authGuards, missingGuards []string
					exposure := AuditExposureUnknown
					permExpr, hasPerm := extractPermissionCallbackExpr(block)
					if !hasPerm {
						exposure = AuditExposureUnauthenticated
						missingGuards = append(missingGuards, "missing_rest_permission_callback")
					} else {
						authGuards = append(authGuards, sanitizeSurfaceSnippet("permission_callback => "+permExpr))
						lowerPerm := strings.ToLower(permExpr)
						if wpCapabilityCheckRe.MatchString(permExpr) {
							capChecks = extractUniqueMatches(wpCapabilityCheckRe, permExpr, 5)
							exposure = classifyExposureFromText(AuditExposureAuthenticated, permExpr, capChecks, authGuards)
						} else if wpAuthFlowRe.MatchString(permExpr) {
							exposure = AuditExposureAuthenticated
						} else if strings.Contains(lowerPerm, "__return_true") || strings.Contains(lowerPerm, "return true") {
							exposure = AuditExposureUnauthenticated
							missingGuards = append(missingGuards, "permissive_rest_permission_callback")
						} else {
							permFnName := extractPHPHandlerName(permExpr)
							if pfn, ok := findPHPFunction(phpFuncs, permFnName, f.Path); ok {
								capChecks = append([]string(nil), pfn.capChecks...)
								nonceChecks = append([]string(nil), pfn.nonceChecks...)
								if pfn.hasAdminCap {
									exposure = AuditExposureAdmin
								} else if len(capChecks) > 0 || pfn.hasAuthFlow {
									exposure = AuditExposureAuthenticated
								} else if pfn.hasReturnTrue {
									exposure = AuditExposureUnauthenticated
									missingGuards = append(missingGuards, "permissive_rest_permission_callback")
								} else {
									exposure = AuditExposureAuthenticated
								}
							} else {
								exposure = AuditExposureAuthenticated
							}
						}
					}
					if fn, ok := findPHPFunction(phpFuncs, handler, f.Path); ok {
						capChecks = appendUniqueStrings(capChecks, fn.capChecks)
						nonceChecks = appendUniqueStrings(nonceChecks, fn.nonceChecks)
						setFileExposure(fn.file, exposure)
					}
					setFileExposure(f.Path, exposure)
					addEntry(AuditSurfaceEntry{
						Kind:             "wp_rest_route",
						Ecosystem:        "wordpress",
						File:             f.Path,
						Line:             lineNo,
						Symbol:           symbol,
						Handler:          handler,
						Exposure:         exposure,
						CapabilityChecks: capChecks,
						NonceChecks:      nonceChecks,
						AuthGuards:       authGuards,
						MissingGuards:    missingGuards,
						EvidenceSnippet:  line,
					})
					if exposure == AuditExposureUnauthenticated && wpRestMutatingMethodRe.MatchString(block) && len(capChecks) == 0 {
						addDet(deterministicAuditFinding{
							Severity:     "high",
							File:         f.Path,
							Line:         lineNo,
							Category:     "security",
							Exposure:     AuditExposureUnauthenticated,
							Title:        fmt.Sprintf("Mutating WordPress REST route '%s' allows unauthenticated access without capability check", symbol),
							Evidence:     line,
							SurfaceEntry: symbol,
						})
					}
				}

				// add_shortcode
				if m := wpAddShortcodeRe.FindStringSubmatch(line); m != nil {
					tag := m[1]
					handler := extractPHPHandlerName(m[2])
					var capChecks, nonceChecks []string
					if fn, ok := findPHPFunction(phpFuncs, handler, f.Path); ok {
						capChecks = append([]string(nil), fn.capChecks...)
						nonceChecks = append([]string(nil), fn.nonceChecks...)
						setFileExposure(fn.file, AuditExposureUnauthenticated)
					}
					setFileExposure(f.Path, AuditExposureUnauthenticated)
					addEntry(AuditSurfaceEntry{
						Kind:             "wp_shortcode",
						Ecosystem:        "wordpress",
						File:             f.Path,
						Line:             lineNo,
						Symbol:           tag,
						Handler:          handler,
						Exposure:         AuditExposureUnauthenticated,
						CapabilityChecks: capChecks,
						NonceChecks:      nonceChecks,
						EvidenceSnippet:  line,
					})
				}
			}

		case "go":
			for i, line := range lines {
				lineNo := i + 1
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "//") {
					continue
				}
				if m := goAuthGuardRe.FindString(line); m != "" {
					addGuard("go_auth_guard", f.Path, lineNo, trimmed)
				}
				if m := goRouteRe.FindStringSubmatch(line); m != nil {
					route := m[1]
					win := routeWindow(lines, i, 12, goRouteRe)
					guards := extractUniqueMatches(goAuthGuardRe, win, 5)
					exp := classifyExposureFromText(AuditExposureUnauthenticated, win, nil, guards)
					if len(guards) == 0 && (strings.Contains(route, "/admin") || strings.Contains(route, "/internal")) {
						exp = AuditExposureAdmin
					}
					setFileExposure(f.Path, exp)
					addEntry(AuditSurfaceEntry{
						Kind:            "http_route",
						Ecosystem:       "go",
						File:            f.Path,
						Line:            lineNo,
						Symbol:          route,
						Exposure:        exp,
						AuthGuards:      guards,
						EvidenceSnippet: line,
					})
				}
			}

		case "typescript", "javascript":
			for i, line := range lines {
				lineNo := i + 1
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
					continue
				}
				if m := jsAuthGuardRe.FindString(line); m != "" {
					addGuard("js_auth_guard", f.Path, lineNo, trimmed)
				}
				if m := jsRouteRe.FindStringSubmatch(line); m != nil {
					method := strings.ToUpper(m[1])
					route := m[2]
					win := routeWindow(lines, i, 12, jsRouteRe)
					guards := extractUniqueMatches(jsAuthGuardRe, win, 5)
					exp := classifyExposureFromText(AuditExposureUnauthenticated, win, nil, guards)
					setFileExposure(f.Path, exp)
					addEntry(AuditSurfaceEntry{
						Kind:            "http_route",
						Ecosystem:       eco,
						File:            f.Path,
						Line:            lineNo,
						Symbol:          method + " " + route,
						Exposure:        exp,
						AuthGuards:      guards,
						EvidenceSnippet: line,
					})
				} else if m := jsNextHandlerRe.FindStringSubmatch(line); m != nil {
					method := m[1]
					win := routeWindow(lines, i, 20, jsNextHandlerRe)
					guards := extractUniqueMatches(jsAuthGuardRe, win, 5)
					exp := classifyExposureFromText(AuditExposureUnauthenticated, win, nil, guards)
					setFileExposure(f.Path, exp)
					addEntry(AuditSurfaceEntry{
						Kind:            "http_route",
						Ecosystem:       eco,
						File:            f.Path,
						Line:            lineNo,
						Symbol:          method + " " + f.Path,
						Exposure:        exp,
						AuthGuards:      guards,
						EvidenceSnippet: line,
					})
				}
			}

		case "python":
			for i, line := range lines {
				lineNo := i + 1
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "#") {
					continue
				}
				if m := pyAuthGuardRe.FindString(line); m != "" {
					addGuard("py_auth_guard", f.Path, lineNo, trimmed)
				}
				if m := pyRouteDecoratorRe.FindStringSubmatch(line); m != nil {
					method := strings.ToUpper(m[1])
					route := m[2]
					win := routeWindow(lines, i, 12, pyRouteDecoratorRe)
					guards := extractUniqueMatches(pyAuthGuardRe, win, 5)
					exp := classifyExposureFromText(AuditExposureUnauthenticated, win, nil, guards)
					setFileExposure(f.Path, exp)
					addEntry(AuditSurfaceEntry{
						Kind:            "http_route",
						Ecosystem:       "python",
						File:            f.Path,
						Line:            lineNo,
						Symbol:          method + " " + route,
						Exposure:        exp,
						AuthGuards:      guards,
						EvidenceSnippet: line,
					})
				} else if m := pyDjangoPathRe.FindStringSubmatch(line); m != nil {
					route := m[1]
					handler := m[2]
					win := routeWindow(lines, i, 6, pyDjangoPathRe)
					guards := extractUniqueMatches(pyAuthGuardRe, win, 5)
					exp := classifyExposureFromText(AuditExposureUnauthenticated, win, nil, guards)
					setFileExposure(f.Path, exp)
					addEntry(AuditSurfaceEntry{
						Kind:            "http_route",
						Ecosystem:       "python",
						File:            f.Path,
						Line:            lineNo,
						Symbol:          route,
						Handler:         handler,
						Exposure:        exp,
						AuthGuards:      guards,
						EvidenceSnippet: line,
					})
				}
			}

		case "rust":
			for i, line := range lines {
				lineNo := i + 1
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "//") {
					continue
				}
				if m := rustAuthGuardRe.FindString(line); m != "" {
					addGuard("rust_auth_guard", f.Path, lineNo, trimmed)
				}
				if m := rustAttrRouteRe.FindStringSubmatch(line); m != nil {
					method := strings.ToUpper(m[1])
					route := m[2]
					win := routeWindow(lines, i, 12, rustAttrRouteRe)
					guards := extractUniqueMatches(rustAuthGuardRe, win, 5)
					exp := classifyExposureFromText(AuditExposureUnauthenticated, win, nil, guards)
					setFileExposure(f.Path, exp)
					addEntry(AuditSurfaceEntry{
						Kind:            "http_route",
						Ecosystem:       "rust",
						File:            f.Path,
						Line:            lineNo,
						Symbol:          method + " " + route,
						Exposure:        exp,
						AuthGuards:      guards,
						EvidenceSnippet: line,
					})
				} else if m := rustAxumRouteRe.FindStringSubmatch(line); m != nil {
					route := m[1]
					win := routeWindow(lines, i, 12, rustAxumRouteRe)
					guards := extractUniqueMatches(rustAuthGuardRe, win, 5)
					exp := classifyExposureFromText(AuditExposureUnauthenticated, win, nil, guards)
					setFileExposure(f.Path, exp)
					addEntry(AuditSurfaceEntry{
						Kind:            "http_route",
						Ecosystem:       "rust",
						File:            f.Path,
						Line:            lineNo,
						Symbol:          route,
						Exposure:        exp,
						AuthGuards:      guards,
						EvidenceSnippet: line,
					})
				}
			}
		}
	}

	// Second pass: conservative line-level PHP security sink scan AFTER all
	// files' entry points have been indexed so cross-file handler registrations
	// propagate their exposure level accurately.
	for _, f := range files {
		eco := auditEcosystemForFile(f.Path, f.Content)
		if eco != "wordpress" && eco != "php" {
			continue
		}
		exp := fileExposure[f.Path]
		if exp == "" {
			exp = AuditExposureUnknown
		}
		lines := strings.Split(f.Content, "\n")
		for i, line := range lines {
			lineNo := i + 1
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "#") {
				continue
			}
			// 1. Direct $wpdb query with interpolated variable/superglobal and no $wpdb->prepare
			if phpWpdbSQLSinkRe.MatchString(line) && !phpWpdbPrepareRe.MatchString(line) && phpVarInterpRe.MatchString(line) {
				if phpSuperglobalRe.MatchString(line) || (strings.Contains(line, "\"") && strings.Contains(line, "$")) || (strings.Contains(line, ".") && strings.Contains(line, "$")) {
					addDet(deterministicAuditFinding{
						Severity: "critical",
						File:     f.Path,
						Line:     lineNo,
						Category: "security",
						Exposure: exp,
						Title:    "Unparameterized WordPress $wpdb SQL query interpolates dynamic input without $wpdb->prepare()",
						Evidence: line,
					})
				}
			}
			// 2. Command execution with user superglobal and no shell escaping
			if phpExecSinkRe.MatchString(line) && phpSuperglobalRe.MatchString(line) && !phpShellEscapeRe.MatchString(line) {
				addDet(deterministicAuditFinding{
					Severity: "critical",
					File:     f.Path,
					Line:     lineNo,
					Category: "security",
					Exposure: exp,
					Title:    "OS command execution passes unsanitized request input directly to shell sink",
					Evidence: line,
				})
			}
			// 3. Unsafe PHP unserialize on request input without allowed_classes => false
			if phpUnserializeSinkRe.MatchString(line) && phpSuperglobalRe.MatchString(line) && !phpAllowedClassesRe.MatchString(line) {
				addDet(deterministicAuditFinding{
					Severity: "critical",
					File:     f.Path,
					Line:     lineNo,
					Category: "security",
					Exposure: exp,
					Title:    "Unsafe PHP unserialize() on untrusted request input enables object injection",
					Evidence: line,
				})
			}
			// 4. eval() on request input
			if phpEvalSinkRe.MatchString(line) && phpSuperglobalRe.MatchString(line) {
				addDet(deterministicAuditFinding{
					Severity: "critical",
					File:     f.Path,
					Line:     lineNo,
					Category: "security",
					Exposure: exp,
					Title:    "Dynamic eval() executes untrusted request input",
					Evidence: line,
				})
			}
			// 5. Dynamic file inclusion or file write/delete with superglobal without path containment
			if (phpFileIncludeSinkRe.MatchString(line) || phpFileWriteSinkRe.MatchString(line)) && !phpPathSafeRe.MatchString(line) {
				addDet(deterministicAuditFinding{
					Severity: "high",
					File:     f.Path,
					Line:     lineNo,
					Category: "security",
					Exposure: exp,
					Title:    "File operation uses untrusted request path without basename/realpath containment",
					Evidence: line,
				})
			}
			// 6. Direct echo/print of request superglobal without output escaping
			if phpEchoSuperglobalRe.MatchString(line) && !phpEscapeOutputRe.MatchString(line) {
				addDet(deterministicAuditFinding{
					Severity: "high",
					File:     f.Path,
					Line:     lineNo,
					Category: "security",
					Exposure: exp,
					Title:    "Reflected XSS: unescaped request input written directly to HTTP output",
					Evidence: line,
				})
			}
		}
	}

	// Deterministic sort of ecosystems and entry points (highest exposure first).
	for eco := range ecosystems {
		surface.EcosystemsDetected = append(surface.EcosystemsDetected, eco)
	}
	sort.Strings(surface.EcosystemsDetected)

	sort.Slice(surface.EntryPoints, func(i, j int) bool {
		wi := auditExposureWeight(surface.EntryPoints[i].Exposure)
		wj := auditExposureWeight(surface.EntryPoints[j].Exposure)
		if wi != wj {
			return wi > wj
		}
		if surface.EntryPoints[i].File != surface.EntryPoints[j].File {
			return surface.EntryPoints[i].File < surface.EntryPoints[j].File
		}
		if surface.EntryPoints[i].Line != surface.EntryPoints[j].Line {
			return surface.EntryPoints[i].Line < surface.EntryPoints[j].Line
		}
		return surface.EntryPoints[i].Symbol < surface.EntryPoints[j].Symbol
	})

	// Compute summary counts.
	summary := AuditSurfaceSummary{
		TotalEntryPoints:     len(surface.EntryPoints),
		CapabilityCheckCount: len(surface.AccessControl.CapabilityChecks),
		NonceCheckCount:      len(surface.AccessControl.NonceChecks),
		AuthGuardCount:       len(surface.AccessControl.AuthGuards),
	}
	for _, ep := range surface.EntryPoints {
		switch ep.Exposure {
		case AuditExposureUnauthenticated:
			summary.UnauthenticatedCount++
		case AuditExposureAuthenticated:
			summary.AuthenticatedCount++
		case AuditExposureAdmin:
			summary.AdminCount++
		default:
			summary.UnknownExposureCount++
		}
		if len(ep.MissingGuards) > 0 {
			summary.UnguardedEntryPoints++
		}
	}
	surface.Summary = summary

	return surface, detFindings
}

// routeWindow captures the lines belonging to one route declaration and its
// immediate handler body, stopping before the next route declaration or blank
// separator line so adjacent routes do not inherit each other's auth guards.
func routeWindow(lines []string, idx, maxForward int, routeRe *regexp.Regexp) string {
	end := idx + 1
	limit := idx + maxForward
	if limit > len(lines) {
		limit = len(lines)
	}
	for j := idx + 1; j < limit; j++ {
		if strings.TrimSpace(lines[j]) == "" {
			break
		}
		if routeRe != nil && routeRe.MatchString(lines[j]) {
			break
		}
		end = j + 1
	}
	return strings.Join(lines[idx:end], "\n")
}

func appendUniqueStrings(dst, extra []string) []string {
	if len(extra) == 0 {
		return dst
	}
	seen := make(map[string]bool, len(dst))
	for _, s := range dst {
		seen[s] = true
	}
	for _, s := range extra {
		if !seen[s] {
			seen[s] = true
			dst = append(dst, s)
		}
	}
	return dst
}

// auditExposureWeight implements unauthenticated > authenticated > admin.
func auditExposureWeight(exposure string) int {
	switch exposure {
	case AuditExposureUnauthenticated:
		return 3
	case AuditExposureAuthenticated:
		return 2
	case AuditExposureAdmin:
		return 1
	case "":
		return 0
	default:
		return 1
	}
}

func auditSeverityWeight(severity string) int {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return 5
	case "high":
		return 4
	case "medium":
		return 3
	case "low":
		return 2
	default:
		return 1
	}
}

// formatAuditSurfaceContext renders a compact, redacted attack-surface map
// passed to the review pipeline via DiffContext so the model focuses on real
// entry points, exposure levels, and missing authorization/nonce guards.
func formatAuditSurfaceContext(surface AuditSurfaceMap) string {
	var b strings.Builder
	b.WriteString("FULL CODEBASE AUDIT MODE (whole repository/bundle scan, not a diff).\n")
	if len(surface.EcosystemsDetected) > 0 {
		b.WriteString("Ecosystems detected: " + strings.Join(surface.EcosystemsDetected, ", ") + "\n")
	}
	fmt.Fprintf(&b, "Surface summary: %d entry points (%d unauthenticated, %d authenticated, %d admin, %d unguarded); %d capability checks, %d nonce checks, %d auth guards.\n",
		surface.Summary.TotalEntryPoints,
		surface.Summary.UnauthenticatedCount,
		surface.Summary.AuthenticatedCount,
		surface.Summary.AdminCount,
		surface.Summary.UnguardedEntryPoints,
		surface.Summary.CapabilityCheckCount,
		surface.Summary.NonceCheckCount,
		surface.Summary.AuthGuardCount,
	)
	if len(surface.EntryPoints) > 0 {
		b.WriteString("Mapped entry points (ordered by exposure):\n")
		for _, ep := range surface.EntryPoints {
			line := fmt.Sprintf("- [%s][%s] %s:%d %s", ep.Exposure, ep.Kind, ep.File, ep.Line, ep.Symbol)
			if ep.Handler != "" {
				line += " -> " + ep.Handler
			}
			if len(ep.MissingGuards) > 0 {
				line += " MISSING(" + strings.Join(ep.MissingGuards, ",") + ")"
			}
			if len(ep.CapabilityChecks) > 0 {
				line += " caps(" + strings.Join(ep.CapabilityChecks, "; ") + ")"
			}
			if len(ep.NonceChecks) > 0 {
				line += " nonces(" + strings.Join(ep.NonceChecks, "; ") + ")"
			}
			line += "\n"
			if b.Len()+len(line) > maxAuditDiffContextChars-256 {
				b.WriteString("- ... (additional entry points omitted for context budget)\n")
				break
			}
			b.WriteString(line)
		}
	}
	return redactSecretsInText(b.String())
}
