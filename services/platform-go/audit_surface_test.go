package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBuildAuditSurfaceMapWordPressCoverage(t *testing.T) {
	wpPlugin := `<?php
/*
 * Plugin Name: Sample Bounty Fixture
 */
add_action('wp_ajax_nopriv_export_data', 'sample_export_handler');
add_action('wp_ajax_save_settings', array($this, 'sample_save_settings'));
add_action('admin_post_nopriv_public_form', 'sample_public_form');
add_action('admin_post_delete_item', 'sample_delete_item');
add_shortcode('sample_widget', 'sample_widget_shortcode');

add_action('rest_api_init', function() {
    register_rest_route('sample/v1', '/wipe', array(
        'methods' => 'POST',
        'callback' => 'sample_rest_wipe',
        'permission_callback' => '__return_true',
    ));
    register_rest_route('sample/v1', '/admin-config', array(
        'methods' => 'POST',
        'callback' => 'sample_rest_admin',
        'permission_callback' => function() { return current_user_can('manage_options'); },
    ));
});

function sample_export_handler() {
    global $wpdb;
    $id = $_POST['id'];
    $wpdb->query("DELETE FROM {$wpdb->prefix}items WHERE id = " . $_POST['id']);
}

function sample_save_settings() {
    check_ajax_referer('sample_nonce', 'nonce');
    if (!current_user_can('manage_options')) {
        wp_die('Forbidden');
    }
    update_option('sample_opt', sanitize_text_field($_POST['val']));
}

function sample_public_form() {
    echo $_GET['msg'];
}

function sample_delete_item() {
    if (!wp_verify_nonce($_POST['_wpnonce'], 'del_item')) {
        wp_die('Bad nonce');
    }
    if (!current_user_can('edit_posts')) {
        wp_die('No cap');
    }
    wp_delete_post(intval($_POST['post_id']));
}

function sample_widget_shortcode($atts) {
    return '<div>ok</div>';
}
`
	surface, detFindings := buildAuditSurfaceMap([]ReviewContentItem{
		{Path: "sample-plugin.php", Content: wpPlugin},
	}, "wordpress")

	if len(surface.EcosystemsDetected) == 0 || surface.EcosystemsDetected[0] != "wordpress" {
		t.Fatalf("expected wordpress ecosystem detected, got %v", surface.EcosystemsDetected)
	}
	if surface.FilesScanned != 1 {
		t.Fatalf("expected 1 file scanned, got %d", surface.FilesScanned)
	}

	bySymbol := make(map[string]AuditSurfaceEntry)
	for _, ep := range surface.EntryPoints {
		bySymbol[ep.Symbol] = ep
	}

	// Verify all required WP surfaces are mapped with accurate exposure levels.
	wantExposure := map[string]struct {
		kind     string
		exposure string
	}{
		"wp_ajax_nopriv_export_data":    {kind: "wp_ajax_nopriv", exposure: AuditExposureUnauthenticated},
		"wp_ajax_save_settings":         {kind: "wp_ajax", exposure: AuditExposureAdmin},
		"admin_post_nopriv_public_form": {kind: "admin_post_nopriv", exposure: AuditExposureUnauthenticated},
		"admin_post_delete_item":        {kind: "admin_post", exposure: AuditExposureAuthenticated},
		"sample_widget":                 {kind: "wp_shortcode", exposure: AuditExposureUnauthenticated},
		"sample/v1/wipe":                {kind: "wp_rest_route", exposure: AuditExposureUnauthenticated},
		"sample/v1/admin-config":        {kind: "wp_rest_route", exposure: AuditExposureAdmin},
	}
	for sym, want := range wantExposure {
		got, ok := bySymbol[sym]
		if !ok {
			t.Fatalf("missing expected surface entry %q (got keys: %v)", sym, bySymbol)
		}
		if got.Kind != want.kind {
			t.Errorf("entry %q: kind=%q, want %q", sym, got.Kind, want.kind)
		}
		if got.Exposure != want.exposure {
			t.Errorf("entry %q: exposure=%q, want %q", sym, got.Exposure, want.exposure)
		}
	}

	// Verify capability and nonce checks were indexed.
	if surface.Summary.CapabilityCheckCount < 3 {
		t.Fatalf("expected >= 3 capability checks, got %d", surface.Summary.CapabilityCheckCount)
	}
	if surface.Summary.NonceCheckCount < 2 {
		t.Fatalf("expected >= 2 nonce checks, got %d", surface.Summary.NonceCheckCount)
	}

	// Verify guarded handler sample_save_settings has no missing guards.
	if len(bySymbol["wp_ajax_save_settings"].MissingGuards) != 0 {
		t.Errorf("expected guarded wp_ajax_save_settings to have 0 missing guards, got %v", bySymbol["wp_ajax_save_settings"].MissingGuards)
	}
	// Verify unguarded handler wp_ajax_nopriv_export_data flags missing nonce.
	if len(bySymbol["wp_ajax_nopriv_export_data"].MissingGuards) == 0 {
		t.Errorf("expected wp_ajax_nopriv_export_data to flag missing guards")
	}
	// Verify permissive REST route flags permissive_rest_permission_callback.
	if !containsString(bySymbol["sample/v1/wipe"].MissingGuards, "permissive_rest_permission_callback") {
		t.Errorf("expected permissive_rest_permission_callback on sample/v1/wipe, got %v", bySymbol["sample/v1/wipe"].MissingGuards)
	}

	// Verify deterministic findings caught the unparameterized SQLi, reflected XSS, and permissive mutating REST route.
	var sawSQLi, sawXSS, sawRest bool
	for _, f := range detFindings {
		lower := strings.ToLower(f.Title)
		if strings.Contains(lower, "sql") {
			sawSQLi = true
		}
		if strings.Contains(lower, "xss") {
			sawXSS = true
		}
		if strings.Contains(lower, "rest route") {
			sawRest = true
		}
	}
	if !sawSQLi || !sawXSS || !sawRest {
		t.Fatalf("expected SQLi=%v XSS=%v REST=%v deterministic findings, got %+v", sawSQLi, sawXSS, sawRest, detFindings)
	}
}

func TestBuildAuditSurfaceMapCleanTrapZeroDeterministicFindings(t *testing.T) {
	cleanWP := `<?php
/* Plugin Name: Clean Guarded Plugin */
add_action('wp_ajax_save_note', 'clean_save_note');
add_action('rest_api_init', function() {
    register_rest_route('clean/v1', '/note', array(
        'methods' => 'POST',
        'callback' => 'clean_rest_note',
        'permission_callback' => function() { return current_user_can('manage_options'); },
    ));
});

function clean_save_note() {
    check_ajax_referer('clean_note_nonce', 'nonce');
    if (!current_user_can('manage_options')) {
        wp_send_json_error('forbidden', 403);
    }
    global $wpdb;
    $id = absint($_POST['id']);
    $row = $wpdb->get_row($wpdb->prepare("SELECT * FROM {$wpdb->prefix}notes WHERE id = %d", $id));
    echo esc_html($row->title);
}
`
	surface, detFindings := buildAuditSurfaceMap([]ReviewContentItem{
		{Path: "clean.php", Content: cleanWP},
	}, "wordpress")
	if surface.Summary.TotalEntryPoints != 2 {
		t.Fatalf("expected 2 entry points, got %d", surface.Summary.TotalEntryPoints)
	}
	if len(detFindings) != 0 {
		t.Fatalf("expected 0 deterministic findings on clean guarded plugin, got %+v", detFindings)
	}
}

func TestBuildAuditSurfaceMapGenericLanguages(t *testing.T) {
	files := []ReviewContentItem{
		{
			Path: "server.go",
			Content: `package main
func routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/public/ping", handlePing)
	mux.HandleFunc("DELETE /v1/admin/users", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.Authenticate(r); !ok { return }
	})
}`,
		},
		{
			Path: "app.ts",
			Content: `import express from 'express'
app.get('/health', (_req, res) => res.send('ok'))
app.post('/api/items', requireAuth, (req, res) => res.json({ ok: true }))
`,
		},
		{
			Path: "views.py",
			Content: `@app.post("/webhook")
def webhook():
    return {"ok": True}

@router.delete("/admin/purge")
@admin_required
def purge():
    return {"ok": True}
`,
		},
		{
			Path: "routes.rs",
			Content: `#[get("/public/status")]
async fn status() -> &'static str { "ok" }

#[post("/account/keys")]
async fn create_key(user: AuthUser) -> &'static str { "ok" }
`,
		},
	}

	surface, _ := buildAuditSurfaceMap(files, "auto")
	if len(surface.EcosystemsDetected) != 4 {
		t.Fatalf("expected 4 ecosystems (go, python, rust, typescript), got %v", surface.EcosystemsDetected)
	}
	if surface.Summary.TotalEntryPoints < 8 {
		t.Fatalf("expected at least 8 entry points across Go/TS/Python/Rust, got %d (%+v)", surface.Summary.TotalEntryPoints, surface.EntryPoints)
	}
	if surface.Summary.UnauthenticatedCount == 0 || surface.Summary.AuthenticatedCount == 0 || surface.Summary.AdminCount == 0 {
		t.Fatalf("expected mix of unauthenticated/authenticated/admin exposures, got %+v", surface.Summary)
	}
}

func TestBuildAuditSurfaceMapMultilinePermissionClosureAdminAndUTF8(t *testing.T) {
	php := `<?php
/* Plugin Name: Multiline Closure Check */
add_action('rest_api_init', function() {
    register_rest_route('secure/v1', '/settings', array(
        'methods' => 'POST',
        'callback' => 'secure_save',
        'permission_callback' => function() {
            if (!current_user_can('manage_options')) {
                return false;
            }
            return true;
        },
    ));
});
function secure_save() {
    echo $_GET['x']; // ` + strings.Repeat("🚀", 260) + `
}
`
	surface, det := buildAuditSurfaceMap([]ReviewContentItem{
		{Path: "secure.php", Content: php},
	}, "wordpress")
	if len(surface.EntryPoints) != 1 {
		t.Fatalf("expected 1 entry point, got %d", len(surface.EntryPoints))
	}
	ep := surface.EntryPoints[0]
	if ep.Exposure != AuditExposureAdmin {
		t.Fatalf("expected admin exposure for multiline capability closure, got %q (missing=%v)", ep.Exposure, ep.MissingGuards)
	}
	if len(ep.MissingGuards) != 0 {
		t.Fatalf("expected no missing guards, got %v", ep.MissingGuards)
	}
	if len(det) != 1 {
		t.Fatalf("expected 1 deterministic XSS finding, got %d: %+v", len(det), det)
	}
	if det[0].Exposure != AuditExposureAdmin {
		t.Fatalf("expected admin exposure inherited on file sink, got %q", det[0].Exposure)
	}
	if !strings.HasSuffix(det[0].Evidence, "...") || !utf8.ValidString(det[0].Evidence) {
		t.Fatalf("expected long UTF-8 snippet to be truncated cleanly with valid UTF-8 and ellipsis, got %q", det[0].Evidence)
	}
}
