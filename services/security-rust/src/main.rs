use axum::{
    extract::{
        rejection::{BytesRejection, FailedToBufferBody, JsonRejection},
        DefaultBodyLimit, Json, State,
    },
    http::{header, HeaderMap, HeaderValue, Request, StatusCode},
    middleware,
    response::{IntoResponse, Response},
    routing::{get, post},
    Router,
};
use rand::{rngs::SysRng, TryRng};
use serde::{Deserialize, Serialize};
use std::{
    collections::HashMap,
    env,
    hash::{Hash, Hasher},
    net::SocketAddr,
    sync::{Arc, Mutex, RwLock},
    time::{Duration, Instant},
};
use subtle::ConstantTimeEq;
use tower_http::{limit::RequestBodyLimitLayer, timeout::TimeoutLayer};

mod security_rules;

const MAX_REQUEST_BODY_BYTES: usize = 16 * 1024;
const MAX_COMMAND_BYTES: usize = 4 * 1024;
const REQUEST_TIMEOUT: Duration = Duration::from_secs(5);
const RATE_LIMIT_WINDOW: Duration = Duration::from_secs(1);
const RATE_LIMIT_REQUESTS: u64 = 30;
const MAX_AUDIT_EVENTS: usize = 1024;
const MAX_RATE_LIMIT_BUCKETS: usize = 1024;
const AUTH_ENV: &str = "VERIFORGE_SECURITY_TOKEN";
const ADMIN_AUTH_ENV: &str = "VERIFORGE_SECURITY_ADMIN_TOKEN";

const MAX_CONCURRENT_SCANS: usize = 8;

#[derive(Clone)]
struct AppState {
    token: Arc<RwLock<Arc<str>>>,
    admin_token: Arc<RwLock<Option<Arc<str>>>>,
    validation_aggregate_rate_limit: Arc<Mutex<RateLimitState>>,
    validation_rate_limit: Arc<Mutex<RateLimitBuckets>>,
    admin_rate_limit: Arc<Mutex<RateLimitBuckets>>,
    auth_failure_rate_limit: Arc<Mutex<RateLimitState>>,
    public_rate_limit: Arc<Mutex<RateLimitState>>,
    scan_slots: Arc<tokio::sync::Semaphore>,
    audit: Arc<Mutex<Vec<AuditEvent>>>,
    request_sequence: Arc<std::sync::atomic::AtomicU64>,
}

struct RateLimitState {
    window_started: Instant,
    requests: u64,
}

type RateLimitBuckets = HashMap<u64, RateLimitState>;

#[derive(Clone)]
struct AuditEvent {
    event: &'static str,
    request_id: String,
}

#[derive(Serialize)]
struct Health {
    service: &'static str,
    status: &'static str,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ValidateRequest {
    command: String,
}

#[derive(Serialize)]
struct ValidateResponse {
    allowed: bool,
    reason: &'static str,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ScanRequest {
    source: String,
}

#[derive(Serialize)]
struct ScanResponse {
    findings: Vec<ScanFinding>,
}

#[derive(Debug, PartialEq, Eq, Serialize)]
struct ScanFinding {
    severity: &'static str,
    line: usize,
    message: String,
}

#[derive(Serialize)]
struct AdminResponse {
    status: &'static str,
}

#[derive(Serialize)]
struct ErrorResponse {
    error: ErrorBody,
}

#[derive(Serialize)]
struct ErrorBody {
    code: &'static str,
    message: &'static str,
}

#[derive(Debug)]
enum ApiError {
    Unauthorized,
    InvalidRequest,
    PayloadTooLarge,
    UnsupportedMediaType,
    RateLimited,
}

impl IntoResponse for ApiError {
    fn into_response(self) -> Response {
        let (status, code, message) = match self {
            Self::Unauthorized => (
                StatusCode::UNAUTHORIZED,
                "unauthorized",
                "authentication required",
            ),
            Self::InvalidRequest => (
                StatusCode::BAD_REQUEST,
                "invalid_request",
                "request is invalid",
            ),
            Self::PayloadTooLarge => (
                StatusCode::PAYLOAD_TOO_LARGE,
                "payload_too_large",
                "request body is too large",
            ),
            Self::UnsupportedMediaType => (
                StatusCode::UNSUPPORTED_MEDIA_TYPE,
                "unsupported_media_type",
                "content type must be application/json",
            ),
            Self::RateLimited => (
                StatusCode::TOO_MANY_REQUESTS,
                "rate_limited",
                "too many requests",
            ),
        };
        (
            status,
            Json(ErrorResponse {
                error: ErrorBody { code, message },
            }),
        )
            .into_response()
    }
}

async fn health(State(state): State<AppState>) -> Result<Json<Health>, ApiError> {
    check_rate_limit(&state.public_rate_limit)?;
    Ok(Json(Health {
        service: "security-rust",
        status: "ok",
    }))
}

async fn validate(
    State(state): State<AppState>,
    headers: HeaderMap,
    json: Result<Json<ValidateRequest>, JsonRejection>,
) -> Result<Json<ValidateResponse>, ApiError> {
    let authorization_id = authenticate_with_failure_limit(&headers, &state)?;
    check_validation_rate_limits(
        &state.validation_aggregate_rate_limit,
        &state.validation_rate_limit,
        authorization_id,
    )?;
    let Json(request) = json.map_err(map_json_rejection)?;
    let reason = validate_command(&request.command);
    Ok(Json(ValidateResponse {
        allowed: reason.is_none(),
        reason: reason.unwrap_or("command passed security policy"),
    }))
}

async fn scan(
    State(state): State<AppState>,
    headers: HeaderMap,
    json: Result<Json<ScanRequest>, JsonRejection>,
) -> Result<Json<ScanResponse>, ApiError> {
    let authorization_id = authenticate_with_failure_limit(&headers, &state)?;
    check_validation_rate_limits(
        &state.validation_aggregate_rate_limit,
        &state.validation_rate_limit,
        authorization_id,
    )?;
    let Json(request) = json.map_err(map_json_rejection)?;
    let _permit = state
        .scan_slots
        .clone()
        .try_acquire_owned()
        .map_err(|_| ApiError::RateLimited)?;
    let source = request.source;
    let findings = tokio::task::spawn_blocking(move || scan_source(&source))
        .await
        .map_err(|_| ApiError::InvalidRequest)?;
    Ok(Json(ScanResponse { findings }))
}

async fn rotate(
    State(state): State<AppState>,
    headers: HeaderMap,
) -> Result<Json<AdminResponse>, ApiError> {
    let token = generate_token();
    let authorization_id = admin_authenticate_with_failure_limit(&headers, &state)?;
    check_keyed_rate_limit(&state.admin_rate_limit, authorization_id)?;
    replace_token(&state, token)?;
    record_audit(&state, "token_rotated", &headers);
    Ok(Json(AdminResponse { status: "rotated" }))
}

async fn revoke(
    State(state): State<AppState>,
    headers: HeaderMap,
) -> Result<Json<AdminResponse>, ApiError> {
    let authorization_id = admin_authenticate_with_failure_limit(&headers, &state)?;
    check_keyed_rate_limit(&state.admin_rate_limit, authorization_id)?;
    replace_token(&state, String::new())?;
    record_audit(&state, "token_revoked", &headers);
    Ok(Json(AdminResponse { status: "revoked" }))
}

async fn reload(
    State(state): State<AppState>,
    headers: HeaderMap,
) -> Result<Json<AdminResponse>, ApiError> {
    let token = env::var(AUTH_ENV).map_err(|_| ApiError::InvalidRequest)?;
    let candidate = validate_token(&token).map_err(|_| ApiError::InvalidRequest)?;
    let authorization_id = admin_authenticate_with_failure_limit(&headers, &state)?;
    check_keyed_rate_limit(&state.admin_rate_limit, authorization_id)?;
    let mut current_token = state.token.write().expect("token lock poisoned");
    if current_token.is_empty() {
        return Err(ApiError::InvalidRequest);
    }
    *current_token = Arc::from(candidate);
    drop(current_token);
    record_audit(&state, "token_reloaded", &headers);
    Ok(Json(AdminResponse { status: "reloaded" }))
}

fn map_json_rejection(rejection: JsonRejection) -> ApiError {
    match rejection {
        JsonRejection::BytesRejection(BytesRejection::FailedToBufferBody(
            FailedToBufferBody::LengthLimitError(_),
        )) => ApiError::PayloadTooLarge,
        JsonRejection::MissingJsonContentType(_) => ApiError::UnsupportedMediaType,
        _ => ApiError::InvalidRequest,
    }
}

fn authenticate(headers: &HeaderMap, state: &AppState) -> Result<u64, ApiError> {
    let expected = state.token.read().expect("token lock poisoned");
    authenticate_against(headers, expected.as_ref())
}

fn admin_authenticate(headers: &HeaderMap, state: &AppState) -> Result<u64, ApiError> {
    let expected = state.admin_token.read().expect("admin token lock poisoned");
    let expected = expected.as_ref().ok_or(ApiError::Unauthorized)?;
    authenticate_against(headers, expected.as_ref())
}

fn authenticate_against(headers: &HeaderMap, expected: &str) -> Result<u64, ApiError> {
    let provided = bearer_token(headers).ok_or(ApiError::Unauthorized)?;
    if provided.is_empty() || provided.as_bytes().ct_eq(expected.as_bytes()).unwrap_u8() != 1 {
        return Err(ApiError::Unauthorized);
    }
    Ok(authorization_hash_from_token(&provided))
}

fn authenticate_with_failure_limit(headers: &HeaderMap, state: &AppState) -> Result<u64, ApiError> {
    match authenticate(headers, state) {
        Ok(identity) => Ok(identity),
        Err(error) => {
            check_rate_limit(&state.auth_failure_rate_limit).map_err(|_| ApiError::RateLimited)?;
            Err(error)
        }
    }
}

fn admin_authenticate_with_failure_limit(
    headers: &HeaderMap,
    state: &AppState,
) -> Result<u64, ApiError> {
    match admin_authenticate(headers, state) {
        Ok(identity) => Ok(identity),
        Err(error) => {
            check_rate_limit(&state.auth_failure_rate_limit).map_err(|_| ApiError::RateLimited)?;
            Err(error)
        }
    }
}

fn replace_token(state: &AppState, replacement: String) -> Result<(), ApiError> {
    *state.token.write().expect("token lock poisoned") = Arc::from(replacement);
    Ok(())
}

fn bearer_token(headers: &HeaderMap) -> Option<String> {
    let value = headers.get(header::AUTHORIZATION)?.as_bytes();
    let separator = value.iter().position(|byte| *byte == b' ')?;
    if !value[..separator].eq_ignore_ascii_case(b"Bearer") {
        return None;
    }
    let provided = value[separator..]
        .iter()
        .skip_while(|byte| **byte == b' ')
        .copied()
        .collect::<Vec<_>>();
    String::from_utf8(provided).ok()
}

fn record_audit(state: &AppState, event: &'static str, headers: &HeaderMap) {
    let _ = headers;
    let sequence = state
        .request_sequence
        .fetch_add(1, std::sync::atomic::Ordering::Relaxed);
    let request_id = format!("audit-{sequence}");
    let audit_event = AuditEvent { event, request_id };
    eprintln!(
        "security audit event={} request_id={}",
        audit_event.event, audit_event.request_id
    );
    let mut audit = state.audit.lock().expect("audit lock poisoned");
    if audit.len() == MAX_AUDIT_EVENTS {
        audit.remove(0);
    }
    audit.push(audit_event);
}

fn generate_token() -> String {
    let mut bytes = [0_u8; 32];
    SysRng
        .try_fill_bytes(&mut bytes)
        .expect("operating system randomness failed");
    bytes.iter().map(|byte| format!("{byte:02x}")).collect()
}

fn validate_command(command: &str) -> Option<&'static str> {
    if command.is_empty() || command.len() > MAX_COMMAND_BYTES {
        return Some("command is empty or too large");
    }
    if command.chars().any(|character| character.is_control()) {
        return Some("command contains control characters");
    }
    const ALLOWED_COMMANDS: &[&str] = &[
        "cargo check --locked",
        "cargo clippy --locked --all-targets --all-features -- -D warnings",
        "cargo fmt -- --check",
        "cargo test --locked",
        "git diff --check",
        "git status --short",
        "go test ./...",
        "go vet ./...",
        "python -m py_compile services/ai-python/server.py",
    ];
    if ALLOWED_COMMANDS.contains(&command) {
        None
    } else {
        Some("command is not permitted by the security policy")
    }
}

// Deterministic path-traversal review check. It recognizes user-controlled
// path sources (CLI arguments, environment variables, request parameters,
// and function parameters whose name suggests a path), file open/write/
// create sinks, and validation steps (canonicalization, allowlist, or
// traversal rejection). A source that reaches a sink with no intervening
// validation is reported as a finding; hardcoded literals and validated
// paths are not reported. Statements are assembled across line breaks and
// string literals and comments are masked with language-aware rules, but
// the scan remains a heuristic pattern check rather than a dataflow
// analysis.

const PATH_LIKE_NAMES: &[&str] = &["path", "file", "output", "filename", "dest", "target"];
const PATH_SOURCE_ENV_MARKERS: &[&str] = &[
    "os.Getenv(",
    "env::var(",
    "env::var_os(",
    "std::env::var(",
    "os.environ",
    "environ.get(",
    "getenv(",
    "process.env",
];
const PATH_SOURCE_CLI_MARKERS: &[&str] = &[
    "os.Args",
    "argv",
    "flag.String(",
    "StringVar(",
    "add_argument(",
];
const PATH_SOURCE_REQUEST_MARKERS: &[&str] = &[
    "Query().Get(",
    "FormValue(",
    "PostFormValue(",
    "PathValue(",
    "PathParam(",
    "request.args",
    "request.values",
    "request.form",
    "params.get(",
    "args.get(",
    "payload.get(",
    "input.get(",
    "query_params",
];
const PATH_SINK_WRITE_MARKERS: &[&str] = &[
    "os.Create(",
    "os.OpenFile(",
    "os.WriteFile(",
    "ioutil.WriteFile(",
    "fs::write(",
    "File::create(",
    "write_text(",
    "write_bytes(",
    "OpenOptions",
    "os.Mkdir(",
    "os.MkdirAll(",
    "os.Rename(",
    "os.Remove(",
    "os.Truncate(",
    "os.makedirs(",
    "os.mkdir(",
    "os.rename(",
    "os.replace(",
    "os.remove(",
    "os.symlink(",
    "os.link(",
    "shutil.move(",
    "shutil.copy(",
    "shutil.copyfile(",
    "fs.createWriteStream(",
    "fs.writeFile(",
    "fs.writeFileSync(",
    "fs.promises.writeFile(",
];
const PATH_SINK_READ_MARKERS: &[&str] = &[
    "os.Open(",
    "os.ReadFile(",
    "ioutil.ReadFile(",
    "fs::read(",
    "fs::read_to_string(",
    "File::open(",
    "read_text(",
    "read_to_string(",
    "os.Stat(",
    "os.Lstat(",
    "fs::metadata(",
    "ServeFile(",
    "fs.createReadStream(",
    "fs.readFile(",
    "fs.readFileSync(",
    "fs.promises.readFile(",
];
const PATH_SINK_CONSTRUCTION_MARKERS: &[&str] = &[
    "Path::new(",
    "PathBuf::from(",
    "filepath.Join(",
    "path.Join(",
    ".join(",
];
const PATH_SANITIZER_MARKERS: &[&str] = &[
    "canonicalize",
    "canonicalise",
    "evalsymlinks",
    "realpath",
    "starts_with",
    "startswith",
    "hasprefix",
    "has_prefix",
    "isabs",
    "is_absolute",
    "isabsolute",
    "allowlist",
    "allow_list",
    "allowed",
    "whitelist",
    "white_list",
    "sanitize",
    "safe_path",
    "safepath",
    "validatepath",
    "validate_path",
];
// Sanitizer markers that produce a new, validated value. Predicates such as
// isabs only count when their result actually guards control flow.
const PATH_SANITIZER_TRANSFORM_MARKERS: &[&str] = &[
    "canonicalize",
    "canonicalise",
    "evalsymlinks",
    "realpath",
    "sanitize",
    "safe_path",
    "safepath",
    "validatepath",
    "validate_path",
];
const PATH_DOTDOT_REJECTION_HINTS: &[&str] = &[
    "contains", " in ", "find", "index", "any(", "match", "split", "==",
];
const PATH_ASSIGNMENT_KEYWORDS: &[&str] = &[
    "for", "if", "while", "range", "var", "let", "const", "mut", "pub", "return", "go", "defer",
    "func", "fn", "def", "in", "of", "err", "ok", "_", "self", "None", "True", "False",
];
const PATH_DEFINITION_KEYWORDS: &[&str] = &["fn ", "func ", "def ", "function "];
const PATH_DEFINITION_PREFIXES: &[&str] = &[
    "pub ",
    "pub(crate) ",
    "async ",
    "unsafe ",
    "extern ",
    "static ",
];
const PATH_DOTTED_RECEIVERS: &[&str] = &["args", "arg", "opts", "options", "flags"];

#[derive(Clone)]
struct TrackedPath {
    name: String,
    source_kind: &'static str,
    declared_at: usize,
    sanitized: bool,
}

struct ConditionalFrame {
    indent: usize,
    incoming: Vec<TrackedPath>,
}

fn merge_conditional_frame(frame: ConditionalFrame, tracked: &mut Vec<TrackedPath>) {
    for incoming in frame.incoming {
        if let Some(active) = tracked
            .iter_mut()
            .find(|variable| variable.name == incoming.name)
        {
            // The branch may have been skipped, so a value is safe only when
            // both the incoming and branch-local states are safe.
            active.sanitized &= incoming.sanitized;
        } else {
            tracked.push(incoming);
        }
    }
}

fn common_visible_source(first: &str, second: &str) -> String {
    first
        .bytes()
        .zip(second.bytes())
        .map(|(left, right)| {
            if left == right {
                left
            } else if left == b'\n' || right == b'\n' {
                b'\n'
            } else {
                b' '
            }
        })
        .map(char::from)
        .collect()
}

struct MaskedScanSource {
    masked: String,
    uncommented: String,
    python: bool,
    javascript: bool,
}

/// Full deterministic scan: the path-traversal check plus the 20
/// precision-first pattern rules in security_rules (21 rules in total).
/// This is a heuristic pattern scan, not a dataflow analysis or a SAST
/// replacement; an empty result is not proof that source is safe.
fn scan_source(source: &str) -> Vec<ScanFinding> {
    let masked = mask_scan_source(source);
    let mut findings = scan_path_traversal_masked(&masked);
    // Both producers share one ordinary-findings budget.
    let budget = security_rules::MAX_SCAN_FINDINGS.saturating_sub(findings.len());
    findings.extend(security_rules::scan_security_rules(
        &masked.masked,
        &masked.uncommented,
        masked.python,
        masked.javascript,
        logical_statements(&masked.masked),
        budget,
    ));
    findings.sort_by(|left, right| {
        left.line
            .cmp(&right.line)
            .then_with(|| left.message.cmp(&right.message))
    });
    findings.dedup_by(|left, right| left.line == right.line && left.message == right.message);
    if findings.len() > security_rules::MAX_SCAN_FINDINGS + 1 {
        let line = findings[security_rules::MAX_SCAN_FINDINGS].line;
        findings.truncate(security_rules::MAX_SCAN_FINDINGS);
        findings.push(ScanFinding {
            severity: "medium",
            line,
            message: "security scan incomplete: finding limit reached, \
                      so remaining findings were omitted"
                .to_owned(),
        });
    }
    findings
}

#[cfg(test)]
fn scan_path_traversal(source: &str) -> Vec<ScanFinding> {
    scan_path_traversal_masked(&mask_scan_source(source))
}

fn mask_scan_source(source: &str) -> MaskedScanSource {
    // Probe with non-Python masking first so prose inside comments or string
    // literals cannot select the language rules used for the real pass.
    let (probed, _) = mask_source(source, false, false, true, false);
    // Probe Python and Go with backtick contents fully masked. JavaScript
    // template interpolations are executable, but treating them as language
    // evidence before language selection would let literal text in a Go raw
    // string choose the wrong lexer. JavaScript-specific probing still uses
    // the interpolation-aware pass after Python and Go are excluded.
    let (structural, structural_uncommented) = mask_source(source, false, true, true, false);
    // Neither probe alone is authoritative for backtick contents: the
    // JavaScript-aware pass can expose executable interpolations in Go raw
    // strings, while the Go-aware pass can end a JavaScript template early at
    // an escaped backtick. Keep only source visible in both passes before
    // choosing between Python and Go.
    let structural_common = common_visible_source(&structural, &probed);
    let strong_rust = has_rust_declaration_evidence(&structural_common);
    let strong_python = looks_like_python_strong(&structural_common, &structural_uncommented);
    let rust = strong_rust || (has_rust_path_evidence(&structural_common) && !strong_python);
    let python = !rust && looks_like_python(&structural_common, &structural_uncommented);
    let go = !python && looks_like_go(&structural_common);
    let javascript = !python && !go && looks_like_javascript(&probed);
    let (masked, uncommented) = mask_source(source, python, go, javascript, true);
    MaskedScanSource {
        masked,
        uncommented,
        python,
        javascript,
    }
}

fn scan_path_traversal_masked(scan: &MaskedScanSource) -> Vec<ScanFinding> {
    let masked = &scan.masked;
    let uncommented = &scan.uncommented;
    let python = scan.python;
    const MAX_CONDITIONAL_FRAMES: usize = 128;
    const MAX_CONDITIONAL_SNAPSHOT_ENTRIES: usize = 8_192;
    const MAX_TRACKED_PATHS: usize = 1_024;
    const MAX_SCAN_PARSE_BUDGET: usize = 250_000;

    let mut tracked: Vec<TrackedPath> = Vec::new();
    let mut findings: Vec<ScanFinding> = Vec::new();
    // Each conditional opener snapshots incoming provenance. Statements in
    // its body use the active branch-local value; when indentation leaves
    // the body, the active and incoming states are joined conservatively.
    let mut conditional_frames: Vec<ConditionalFrame> = Vec::new();
    let mut retained_snapshot_entries: usize = 0;
    let mut parse_budget: usize = MAX_SCAN_PARSE_BUDGET;
    for (line_number, start, end, _physical_start, indent) in logical_statements(masked) {
        let code = masked[start..end].replace('\n', " ");
        let raw = uncommented[start..end].replace('\n', " ");
        if code.trim().is_empty() {
            continue;
        }
        let split_after_semicolon = start > 0 && masked.as_bytes()[start - 1] == b';';
        while let Some(frame) = conditional_frames.last() {
            if split_after_semicolon || indent > frame.indent {
                break;
            }
            let popped = conditional_frames.pop().expect("frame checked");
            retained_snapshot_entries =
                retained_snapshot_entries.saturating_sub(popped.incoming.len());
            merge_conditional_frame(popped, &mut tracked);
        }
        let (sinks, sinks_truncated) =
            sink_operation_budgeted(&code, &raw, python, &mut parse_budget);
        let kind = statement_kind(&code);
        let guard_sanitizer = rejects_parent_segments(&code, &raw)
            || (matches!(kind, StatementKind::Guard) && sanitizer_marked(&code));
        // Assignment transforms sanitize the value produced by that
        // assignment, not every sink in the right-hand side. A transform that
        // appears only inside a sink operand is handled with that operand.
        let assignment_transform = matches!(kind, StatementKind::Assignment)
            && transform_marked_outside_sink_operands(&code, &sinks);
        if guard_sanitizer {
            for variable in tracked.iter_mut() {
                if mentions_word(&code, &variable.name) {
                    variable.sanitized = true;
                }
            }
        }
        track_function_parameters(&code, line_number, assignment_transform, &mut tracked);
        for call in sinks {
            // A sanitizer that only appears in one sink's own operand clears
            // that sink alone. Within the operand, blank only the values
            // produced by transform calls so an unrelated sanitized component
            // cannot hide a separately tracked component of the same path.
            if guard_sanitizer {
                continue;
            }
            let (flow_operands, flow_raw_operands) =
                blank_transformed_values(call.operands, call.raw_operands);
            let sink_line = line_number
                + masked[start..start + call.marker_offset]
                    .bytes()
                    .filter(|byte| *byte == b'\n')
                    .count();
            if let Some(finding) = describe_flow(
                &flow_operands,
                &flow_raw_operands,
                sink_line,
                call.severity,
                call.operation,
                &tracked,
            ) {
                if !findings.iter().any(|existing| {
                    existing.line == finding.line && existing.message == finding.message
                }) {
                    findings.push(finding);
                }
            }
        }
        // File calls on the right-hand side read the incoming value. Record
        // assignment provenance only after those calls have been checked.
        track_user_controlled_paths(&code, &raw, line_number, assignment_transform, &mut tracked);
        if sinks_truncated {
            findings.push(ScanFinding {
                severity: "medium",
                line: line_number,
                message: "path traversal scan incomplete: too many file operations in one \
                     statement, so later operations were not analyzed"
                    .to_owned(),
            });
        }
        if tracked.len() > MAX_TRACKED_PATHS {
            tracked.truncate(MAX_TRACKED_PATHS);
        }
        if parse_budget == 0 {
            findings.push(ScanFinding {
                severity: "medium",
                line: line_number,
                message: "path traversal scan incomplete: argument parsing work budget exceeded, so remaining statements were not analyzed"
                    .to_owned(),
            });
            break;
        }
        let opens_conditional_block =
            CONDITIONAL_BLOCK_OPENERS.contains(&first_word(&code).as_str());
        if python && opens_conditional_block {
            if conditional_frames.len() >= MAX_CONDITIONAL_FRAMES
                || retained_snapshot_entries.saturating_add(tracked.len())
                    > MAX_CONDITIONAL_SNAPSHOT_ENTRIES
            {
                findings.push(ScanFinding {
                    severity: "medium",
                    line: line_number,
                    message: "path traversal scan incomplete: conditional provenance state budget exceeded, so remaining statements were not analyzed"
                        .to_owned(),
                });
                break;
            }
            retained_snapshot_entries = retained_snapshot_entries.saturating_add(tracked.len());
            conditional_frames.push(ConditionalFrame {
                indent,
                incoming: tracked.clone(),
            });
        }
    }
    findings
}

fn first_word(code: &str) -> String {
    code.trim()
        .chars()
        .take_while(|c| c.is_ascii_alphanumeric() || *c == '_')
        .collect()
}

// Statements that open a block whose body may be skipped at runtime.
const CONDITIONAL_BLOCK_OPENERS: &[&str] = &[
    "if", "elif", "else", "for", "while", "match", "switch", "try", "except", "finally",
];

fn sanitizer_marked(code: &str) -> bool {
    let lower = code.to_ascii_lowercase();
    PATH_SANITIZER_MARKERS
        .iter()
        .any(|marker| lower.contains(marker))
}

fn rejects_parent_segments(code: &str, raw: &str) -> bool {
    // At least one ".." literal must be compared positively; a negated
    // membership check permits parent segments instead of rejecting them.
    // The negation test is local to the literal so an unrelated "not in"
    // elsewhere in a compound guard does not disable a real rejection.
    let mut seen = false;
    let mut rejects = false;
    for literal in ["\"..\"", "'..'"] {
        let mut search = 0;
        while let Some(position) = raw[search..].find(literal).map(|found| found + search) {
            seen = true;
            let after = raw[position + literal.len()..].trim_start();
            let before = raw[..position].trim_end();
            let mut window_start = position.saturating_sub(32);
            while !raw.is_char_boundary(window_start) {
                window_start += 1;
            }
            let window = &raw[window_start..position];
            let lowered_window = window.to_ascii_lowercase();
            let word_before_not = before
                .strip_suffix("not")
                .map(|rest| {
                    rest.chars()
                        .next_back()
                        .is_none_or(|c| !c.is_alphanumeric() && c != '_')
                })
                .unwrap_or(false);
            let negated = after.starts_with("not in")
                || word_before_not
                || lowered_window.contains("!strings.contains")
                || lowered_window.contains("!.contains");
            if !negated {
                rejects = true;
            }
            search = position + literal.len();
        }
    }
    if !seen || !rejects {
        return false;
    }
    PATH_DOTDOT_REJECTION_HINTS
        .iter()
        .any(|hint| code.contains(hint))
}

#[derive(Clone, Copy)]
enum StatementKind {
    Guard,
    Assignment,
    Other,
}

fn statement_kind(code: &str) -> StatementKind {
    let trimmed = code.trim();
    let first_word: String = trimmed
        .chars()
        .take_while(|c| c.is_ascii_alphanumeric() || *c == '_')
        .collect();
    const GUARD_WORDS: &[&str] = &[
        "if", "elif", "while", "unless", "guard", "assert", "raise", "panic", "match", "switch",
        "else",
    ];
    if GUARD_WORDS.contains(&first_word.as_str()) {
        return StatementKind::Guard;
    }
    if parse_assignment(code).is_some() {
        return StatementKind::Assignment;
    }
    StatementKind::Other
}

struct SinkCall<'a> {
    severity: &'static str,
    operation: &'static str,
    operands: &'a str,
    raw_operands: &'a str,
    marker_offset: usize,
    operand_start: usize,
    operand_end: usize,
}

// Finds assignment-result transforms while ignoring transform calls that are
// part of a sink's own path operand. Operand text is blanked in place so byte
// offsets remain stable for nested sinks in the same statement. Merely using a
// sanitizer elsewhere in the right-hand side is not enough: the returned value
// itself must be produced by the transform.
fn transform_marked_outside_sink_operands(code: &str, sinks: &[SinkCall<'_>]) -> bool {
    let mut outside = code.as_bytes().to_vec();
    for call in sinks {
        for byte in &mut outside[call.operand_start..call.operand_end] {
            *byte = b' ';
        }
    }
    let outside = std::str::from_utf8(&outside).unwrap_or(code);
    let Some((_, rhs_offset)) = parse_assignment(code) else {
        return false;
    };
    assignment_result_transformed(&outside[rhs_offset..])
}

fn starts_with_ascii_case_insensitive(bytes: &[u8], start: usize, prefix: &[u8]) -> bool {
    bytes
        .get(start..start + prefix.len())
        .is_some_and(|candidate| candidate.eq_ignore_ascii_case(prefix))
}

fn assignment_result_transformed(expression: &str) -> bool {
    let bytes = expression.as_bytes();
    let (closes, openings) = parenthesis_tables(expression);
    let mut start = 0;
    let mut end = bytes.len();
    loop {
        let before = (start, end);
        while start < end && bytes[start].is_ascii_whitespace() {
            start += 1;
        }
        while end > start && bytes[end - 1].is_ascii_whitespace() {
            end -= 1;
        }
        while end > start && bytes[end - 1] == b';' {
            end -= 1;
            while end > start && bytes[end - 1].is_ascii_whitespace() {
                end -= 1;
            }
        }
        // Rust's try operator and TypeScript's non-null assertion do not
        // change the value produced by the transform.
        while end > start && matches!(bytes[end - 1], b'?' | b'!') {
            end -= 1;
            while end > start && bytes[end - 1].is_ascii_whitespace() {
                end -= 1;
            }
        }
        if starts_with_ascii_case_insensitive(bytes, start, b"await") {
            let after_await = start + 5;
            if after_await >= end || bytes[after_await].is_ascii_whitespace() {
                start = after_await;
                continue;
            }
        }
        if start < end && bytes[start] == b'(' {
            if let Some(close) = closes.get(start).copied().flatten() {
                let mut after = close + 1;
                while after < end && bytes[after].is_ascii_whitespace() {
                    after += 1;
                }
                if after >= end {
                    start += 1;
                    end = close;
                    continue;
                }
            }
        }
        if (start, end) == before {
            break;
        }
    }
    transform_call_covers_expression_with_tables(expression, start, end, &closes, &openings)
}

fn callee_chain_end(bytes: &[u8], mut cursor: usize, end: usize) -> usize {
    if cursor + 1 < end && bytes[cursor] == b':' && bytes[cursor + 1] == b':' {
        cursor += 2;
        while cursor < end && bytes[cursor].is_ascii_whitespace() {
            cursor += 1;
        }
    }
    if cursor >= end
        || !(bytes[cursor].is_ascii_alphabetic() || matches!(bytes[cursor], b'_' | b'$'))
    {
        return cursor;
    }
    while cursor < end && (is_identifier_byte(bytes[cursor]) || bytes[cursor] == b'$') {
        cursor += 1;
    }
    loop {
        let mut separator = cursor;
        while separator < end && bytes[separator].is_ascii_whitespace() {
            separator += 1;
        }
        let separator_len = if separator < end && bytes[separator] == b'.' {
            1
        } else if separator + 1 < end
            && ((bytes[separator] == b':' && bytes[separator + 1] == b':')
                || (bytes[separator] == b'?' && bytes[separator + 1] == b'.'))
        {
            2
        } else {
            break;
        };
        let mut member = separator + separator_len;
        while member < end && bytes[member].is_ascii_whitespace() {
            member += 1;
        }
        if member >= end
            || !(bytes[member].is_ascii_alphabetic() || matches!(bytes[member], b'_' | b'$'))
        {
            break;
        }
        cursor = member;
        while cursor < end && (is_identifier_byte(bytes[cursor]) || bytes[cursor] == b'$') {
            cursor += 1;
        }
    }
    cursor
}

#[derive(Clone, Copy)]
struct CalleeExpression {
    name_start: usize,
    name_end: usize,
    chain_end: usize,
}

fn parenthesis_tables(code: &str) -> (Vec<Option<usize>>, Vec<Option<usize>>) {
    let bytes = code.as_bytes();
    let mut closes = vec![None; bytes.len()];
    let mut openings = vec![None; bytes.len()];
    let mut open_positions = Vec::new();
    for (index, byte) in bytes.iter().enumerate() {
        match byte {
            b'(' => open_positions.push(index),
            b')' => {
                if let Some(open) = open_positions.pop() {
                    closes[open] = Some(index);
                    openings[index] = Some(open);
                }
            }
            _ => {}
        }
    }
    (closes, openings)
}

fn callee_expression_at(
    code: &str,
    start: usize,
    end: usize,
    closes: &[Option<usize>],
) -> Option<CalleeExpression> {
    let bytes = code.as_bytes();
    if start >= end {
        return None;
    }
    if bytes[start] == b'(' {
        let close = closes.get(start).copied().flatten()?;
        let chain_end = close + 1;
        callee_call_open(bytes, chain_end, end)?;
        let mut inner_start = start + 1;
        let mut inner_end = close;
        loop {
            while inner_start < inner_end && bytes[inner_start].is_ascii_whitespace() {
                inner_start += 1;
            }
            while inner_end > inner_start && bytes[inner_end - 1].is_ascii_whitespace() {
                inner_end -= 1;
            }
            if inner_start >= inner_end || bytes[inner_start] != b'(' {
                break;
            }
            let Some(Some(nested_close)) = closes.get(inner_start).copied() else {
                break;
            };
            if nested_close + 1 != inner_end {
                break;
            }
            inner_start += 1;
            inner_end = nested_close;
        }
        let name_end = callee_chain_end(bytes, inner_start, inner_end);
        if name_end == inner_start || name_end != inner_end {
            return None;
        }
        return Some(CalleeExpression {
            name_start: inner_start,
            name_end,
            chain_end,
        });
    }
    let name_end = callee_chain_end(bytes, start, end);
    (name_end > start).then_some(CalleeExpression {
        name_start: start,
        name_end,
        chain_end: name_end,
    })
}

fn callee_call_open(bytes: &[u8], callee_end: usize, end: usize) -> Option<usize> {
    let mut open = callee_end;
    while open < end && bytes[open].is_ascii_whitespace() {
        open += 1;
    }
    if open + 1 < end && bytes[open] == b':' && bytes[open + 1] == b':' {
        open += 2;
        while open < end && bytes[open].is_ascii_whitespace() {
            open += 1;
        }
    }
    if open < end && bytes[open] == b'<' {
        if let Some(close) = generic_angle_end(bytes, open, end) {
            open = close + 1;
            while open < end && bytes[open].is_ascii_whitespace() {
                open += 1;
            }
        }
    }
    (open < end && bytes[open] == b'(').then_some(open)
}

fn transform_call_covers_expression_with_tables(
    expression: &str,
    start: usize,
    end: usize,
    closes: &[Option<usize>],
    openings: &[Option<usize>],
) -> bool {
    if start >= end {
        return false;
    }
    let bytes = expression.as_bytes();
    let simple_transform_close =
        callee_expression_at(expression, start, end, closes).and_then(|callee_expression| {
            let callee = expression[callee_expression.name_start..callee_expression.name_end]
                .to_ascii_lowercase();
            if !PATH_SANITIZER_TRANSFORM_MARKERS
                .iter()
                .any(|marker| callee.contains(marker))
            {
                return None;
            }
            let open = callee_call_open(bytes, callee_expression.chain_end, end)?;
            closes.get(open).copied().flatten()
        });
    let mut expression_start = start;
    while expression_start < end && bytes[expression_start].is_ascii_whitespace() {
        expression_start += 1;
    }

    // Method receivers can themselves be calls, as in
    // Path::new(path).canonicalize(). Extraction postfixes are stripped
    // iteratively against one parenthesis table. Each step consumes at least
    // the nine bytes in `.unwrap()`, so this bound cannot exclude a valid chain.
    let mut current_end = end;
    let max_steps = (end - start) / 9 + 2;
    for _ in 0..max_steps {
        let mut finish = current_end;
        while finish > start && bytes[finish - 1].is_ascii_whitespace() {
            finish -= 1;
        }
        if finish <= start {
            return false;
        }
        if simple_transform_close.is_some_and(|close| close + 1 == finish) {
            return true;
        }
        if bytes[finish - 1] != b')' {
            return false;
        }
        let Some(open) = openings.get(finish - 1).copied().flatten() else {
            return false;
        };
        let mut callee_end = open;
        while callee_end > start && bytes[callee_end - 1].is_ascii_whitespace() {
            callee_end -= 1;
        }
        if callee_end <= start || !is_identifier_byte(bytes[callee_end - 1]) {
            return false;
        }
        let mut callee_start = callee_end;
        while callee_start > start && is_identifier_byte(bytes[callee_start - 1]) {
            callee_start -= 1;
        }
        let method = expression[callee_start..callee_end].to_ascii_lowercase();
        if matches!(method.as_str(), "unwrap" | "expect") {
            let mut receiver_end = callee_start;
            while receiver_end > start && bytes[receiver_end - 1].is_ascii_whitespace() {
                receiver_end -= 1;
            }
            if receiver_end <= start || bytes[receiver_end - 1] != b'.' {
                return false;
            }
            receiver_end -= 1;
            while receiver_end > start && bytes[receiver_end - 1].is_ascii_whitespace() {
                receiver_end -= 1;
            }
            if receiver_end <= start {
                return false;
            }
            current_end = receiver_end;
            continue;
        }
        if !PATH_SANITIZER_TRANSFORM_MARKERS
            .iter()
            .any(|marker| method.contains(marker))
        {
            return false;
        }
        let (chain_start, _) = receiver_bounds(expression, callee_start);
        if chain_start == expression_start {
            return true;
        }
        // Whitespace may separate a leading unary borrow or dereference from
        // its receiver (`& path`). The receiver walk starts at the receiver,
        // while the complete expression starts at that unary prefix.
        let mut prefix = expression_start;
        while prefix < chain_start {
            if bytes[prefix].is_ascii_whitespace() || matches!(bytes[prefix], b'&' | b'*') {
                prefix += 1;
            } else {
                return false;
            }
        }
        return prefix == chain_start && chain_start > expression_start;
    }
    false
}

fn transform_call_spans(code: &str) -> Vec<(usize, usize)> {
    let bytes = code.as_bytes();
    let (closes, _) = parenthesis_tables(code);
    let mut spans = Vec::new();
    let mut index = 0;
    while index < bytes.len() {
        let chain_start = bytes[index] == b'('
            || bytes[index].is_ascii_alphabetic()
            || matches!(bytes[index], b'_' | b'$')
            || (index + 1 < bytes.len() && bytes[index] == b':' && bytes[index + 1] == b':');
        if chain_start {
            if let Some(callee_expression) = callee_expression_at(code, index, bytes.len(), &closes)
            {
                let callee = code[callee_expression.name_start..callee_expression.name_end]
                    .to_ascii_lowercase();
                if PATH_SANITIZER_TRANSFORM_MARKERS
                    .iter()
                    .any(|marker| callee.contains(marker))
                {
                    if let Some(open) =
                        callee_call_open(bytes, callee_expression.chain_end, bytes.len())
                    {
                        if let Some(Some(close)) = closes.get(open).copied() {
                            // For a method transform, the receiver is part of
                            // the value being transformed. This matters when
                            // the receiver itself is a call chain such as
                            // Path::new(path).canonicalize().
                            let span_start = if bytes[index] == b'(' {
                                index
                            } else {
                                receiver_bounds(code, index).0
                            };
                            spans.push((span_start, close + 1));
                            index = close + 1;
                            continue;
                        }
                    }
                }
                // Classify each callee chain once. Arguments are still scanned
                // because the cursor stops before the call opener rather than
                // skipping the call body.
                index = callee_expression.chain_end.max(index + 1);
                continue;
            }
        }
        index += 1;
    }
    spans
}

fn blank_transformed_values(code: &str, aligned: &str) -> (String, String) {
    let mut blanked_code = code.as_bytes().to_vec();
    let mut blanked_aligned = aligned.as_bytes().to_vec();
    for (start, end) in transform_call_spans(code) {
        for index in start..end.min(blanked_code.len()) {
            blanked_code[index] = b' ';
        }
        for index in start..end.min(blanked_aligned.len()) {
            blanked_aligned[index] = b' ';
        }
    }
    (
        String::from_utf8_lossy(&blanked_code).into_owned(),
        String::from_utf8_lossy(&blanked_aligned).into_owned(),
    )
}

const MAX_SINK_CALLS_PER_STATEMENT: usize = 256;
const MAX_SINK_CANDIDATES_PER_STATEMENT: usize = 512;

fn sink_candidate_within_budget(candidates: &mut usize) -> bool {
    if *candidates >= MAX_SINK_CANDIDATES_PER_STATEMENT {
        return false;
    }
    *candidates += 1;
    true
}

fn push_sink_limited<'a>(sinks: &mut Vec<SinkCall<'a>>, call: SinkCall<'a>) -> bool {
    // Nested and repeated markers can overlap. Exact duplicates are already
    // represented and are not truncation. Only a distinct sink rejected by the
    // count budget makes the scan incomplete.
    if sinks.iter().any(|existing| {
        existing.severity == call.severity
            && existing.operation == call.operation
            && existing.operand_start == call.operand_start
            && existing.operand_end == call.operand_end
    }) {
        return true;
    }
    if sinks.len() >= MAX_SINK_CALLS_PER_STATEMENT {
        return false;
    }
    sinks.push(call);
    true
}

#[cfg(test)]
#[allow(dead_code)]
fn sink_operation<'a>(code: &'a str, raw: &'a str, python: bool) -> (Vec<SinkCall<'a>>, bool) {
    let mut budget = 250_000usize;
    sink_operation_budgeted(code, raw, python, &mut budget)
}

fn sink_operation_budgeted<'a>(
    code: &'a str,
    raw: &'a str,
    python: bool,
    parse_budget: &mut usize,
) -> (Vec<SinkCall<'a>>, bool) {
    let mut angle_cache: HashMap<usize, Option<usize>> = HashMap::new();
    // Every sink in the statement is evaluated, including calls nested inside
    // another sink's arguments, so a fixed-path write cannot hide a
    // user-controlled read (or vice versa) later in the same statement.
    let mut sinks = Vec::new();
    let mut truncated = false;
    let mut candidates = 0;
    for marker in PATH_SINK_WRITE_MARKERS {
        let mut search = 0;
        while let Some(position) = code[search..].find(marker).map(|found| found + search) {
            if truncated {
                break;
            }
            if !sink_candidate_within_budget(&mut candidates) {
                truncated = true;
                break;
            }
            if !marker.ends_with('(') {
                truncated |= !push_sink_limited(
                    &mut sinks,
                    SinkCall {
                        severity: "high",
                        operation: "write",
                        operands: code,
                        raw_operands: raw,
                        marker_offset: position,
                        operand_start: 0,
                        operand_end: code.len(),
                    },
                );
            } else {
                let open_index = position + marker.len() - 1;
                if METHOD_PATH_SINKS.contains(marker) && is_method_call(code, position) {
                    truncated |= !push_sink_limited(
                        &mut sinks,
                        receiver_sink(code, raw, position, "high", "write"),
                    );
                } else {
                    truncated |= !push_sink_limited(
                        &mut sinks,
                        write_or_openfile_sink(
                            code,
                            raw,
                            marker,
                            open_index,
                            python,
                            &mut angle_cache,
                            parse_budget,
                        ),
                    );
                }
            }
            search = position + marker.len();
        }
    }
    let mut search = 0;
    while let Some(open_index) = word_open_position_from(code, search) {
        if truncated {
            break;
        }
        if !sink_candidate_within_budget(&mut candidates) {
            truncated = true;
            break;
        }
        truncated |= !push_sink_limited(
            &mut sinks,
            open_sink(
                code,
                raw,
                open_index,
                python,
                &mut angle_cache,
                parse_budget,
            ),
        );
        search = open_index + 5;
    }
    for marker in PATH_SINK_READ_MARKERS {
        let mut search = 0;
        while let Some(position) = code[search..].find(marker).map(|found| found + search) {
            if truncated {
                break;
            }
            if !sink_candidate_within_budget(&mut candidates) {
                truncated = true;
                break;
            }
            let open_index = position + marker.len() - 1;
            if METHOD_PATH_SINKS.contains(marker) && is_method_call(code, position) {
                truncated |= !push_sink_limited(
                    &mut sinks,
                    receiver_sink(code, raw, position, "medium", "read"),
                );
            } else {
                truncated |= !push_sink_limited(
                    &mut sinks,
                    call_sink(
                        code,
                        raw,
                        marker,
                        open_index,
                        "medium",
                        "read",
                        python,
                        &mut angle_cache,
                        parse_budget,
                    ),
                );
            }
            search = position + marker.len();
        }
    }
    let mut transform_spans: Option<Vec<(usize, usize)>> = None;
    'construction_markers: for marker in PATH_SINK_CONSTRUCTION_MARKERS {
        let mut search = 0;
        while !truncated {
            let Some(position) = code[search..].find(marker).map(|offset| offset + search) else {
                break;
            };
            search = position + marker.len();
            // A constructor nested in another sink's selected path operand is
            // already analyzed with that sink. A constructor used as the
            // receiver of a recognized canonicalization is represented by the
            // transformed assignment result rather than as a separate concern.
            if sinks
                .iter()
                .any(|sink| position >= sink.operand_start && position < sink.operand_end)
            {
                continue;
            }
            let spans = transform_spans.get_or_insert_with(|| transform_call_spans(code));
            if spans
                .iter()
                .any(|&(start, end)| position >= start && position < end)
            {
                continue;
            }
            if !sink_candidate_within_budget(&mut candidates) {
                truncated = true;
                break 'construction_markers;
            }
            let open_index = position + marker.len() - 1;
            truncated |= !push_sink_limited(
                &mut sinks,
                call_sink(
                    code,
                    raw,
                    marker,
                    open_index,
                    "medium",
                    "construction",
                    python,
                    &mut angle_cache,
                    parse_budget,
                ),
            );
        }
    }
    if *parse_budget == 0 {
        truncated = true;
    }
    (sinks, truncated)
}

fn write_or_openfile_sink<'a>(
    code: &'a str,
    raw: &'a str,
    marker: &str,
    open_index: usize,
    python: bool,
    angle_cache: &mut HashMap<usize, Option<usize>>,
    parse_budget: &mut usize,
) -> SinkCall<'a> {
    if marker == "os.OpenFile(" {
        if let Some((start, end)) = group_bounds(code, open_index) {
            let flags = arg_bounds_with_cache(code, start, end, !python, angle_cache, parse_budget)
                .get(1)
                .map(|&(argument_start, argument_end)| &raw[argument_start..argument_end])
                .unwrap_or("");
            if !openfile_permits_write(flags) {
                return call_sink(
                    code,
                    raw,
                    marker,
                    open_index,
                    "medium",
                    "read",
                    python,
                    angle_cache,
                    parse_budget,
                );
            }
        }
    }
    call_sink(
        code,
        raw,
        marker,
        open_index,
        "high",
        "write",
        python,
        angle_cache,
        parse_budget,
    )
}

fn openfile_permits_write(flags: &str) -> bool {
    ["O_WRONLY", "O_RDWR", "O_APPEND", "O_CREAT", "O_TRUNC"]
        .iter()
        .any(|flag| flags.contains(flag))
}

// Sinks that take the path as their method receiver rather than their first
// argument, e.g. Path("x").write_text(data) or path.read_text().
const METHOD_PATH_SINKS: &[&str] = &[
    "write_text(",
    "write_bytes(",
    "read_text(",
    "read_to_string(",
];

fn is_method_call(code: &str, marker_start: usize) -> bool {
    let bytes = code.as_bytes();
    let mut index = marker_start;
    while index > 0 && (bytes[index - 1] == b' ' || bytes[index - 1] == b'\t') {
        index -= 1;
    }
    index > 0 && bytes[index - 1] == b'.'
}

fn receiver_sink<'a>(
    code: &'a str,
    raw: &'a str,
    marker_start: usize,
    severity: &'static str,
    operation: &'static str,
) -> SinkCall<'a> {
    let (receiver_start, _) = receiver_bounds(code, marker_start);
    SinkCall {
        severity,
        operation,
        operands: &code[receiver_start..marker_start],
        raw_operands: &raw[receiver_start..marker_start],
        marker_offset: marker_start,
        operand_start: receiver_start,
        operand_end: marker_start,
    }
}

// Walks backwards over an identifier and call chain to find the start of the
// receiver expression that precedes a method call. Whitespace is allowed
// only around the attribute dot so the walk never crosses expression
// operators such as `and` or `+`.
fn receiver_bounds(code: &str, method_start: usize) -> (usize, usize) {
    let bytes = code.as_bytes();
    let mut index = method_start;
    while index > 0 && (bytes[index - 1] == b' ' || bytes[index - 1] == b'\t') {
        index -= 1;
    }
    if index == 0 || bytes[index - 1] != b'.' {
        return (method_start, method_start);
    }
    index -= 1;
    while index > 0 && (bytes[index - 1] == b' ' || bytes[index - 1] == b'\t') {
        index -= 1;
    }
    let mut depth = 0usize;
    while index > 0 {
        let byte = bytes[index - 1];
        if byte == b')' || byte == b']' {
            depth += 1;
        } else if byte == b'(' || byte == b'[' {
            if depth == 0 {
                break;
            }
            depth -= 1;
        } else if depth == 0 {
            let position = index - 1;
            let scope_colon = byte == b':'
                && ((position > 0 && bytes[position - 1] == b':')
                    || (position + 1 < bytes.len() && bytes[position + 1] == b':'));
            let unary_prefix = matches!(byte, b'&' | b'*') && {
                let mut before = position;
                while before > 0 && bytes[before - 1].is_ascii_whitespace() {
                    before -= 1;
                }
                before == 0
                    || matches!(
                        bytes[before - 1],
                        b'(' | b'[' | b'{' | b',' | b';' | b'=' | b'&' | b'*'
                    )
            };
            if !(byte.is_ascii_alphanumeric()
                || byte == b'_'
                || byte == b'.'
                || unary_prefix
                || scope_colon)
            {
                break;
            }
        }
        index -= 1;
    }
    (index, method_start)
}

#[allow(clippy::too_many_arguments)]
fn call_sink<'a>(
    code: &'a str,
    raw: &'a str,
    marker: &str,
    open_index: usize,
    severity: &'static str,
    operation: &'static str,
    python: bool,
    angle_cache: &mut HashMap<usize, Option<usize>>,
    parse_budget: &mut usize,
) -> SinkCall<'a> {
    let Some((start, end)) = group_bounds(code, open_index) else {
        return SinkCall {
            severity,
            operation,
            operands: code,
            raw_operands: raw,
            marker_offset: open_index + 1 - marker.len(),
            operand_start: 0,
            operand_end: code.len(),
        };
    };
    let bounds = arg_bounds_with_cache(code, start, end, !python, angle_cache, parse_budget);
    let (first, count) = path_arg_range(marker, bounds.len(), operation == "construction");
    let Some((operand_start, operand_end)) = operand_span(&bounds, first, count) else {
        return SinkCall {
            severity,
            operation,
            operands: "",
            raw_operands: "",
            marker_offset: open_index + 1 - marker.len(),
            operand_start: 0,
            operand_end: 0,
        };
    };
    SinkCall {
        severity,
        operation,
        operands: &code[operand_start..operand_end],
        raw_operands: &raw[operand_start..operand_end],
        marker_offset: open_index + 1 - marker.len(),
        operand_start,
        operand_end,
    }
}

fn open_sink<'a>(
    code: &'a str,
    raw: &'a str,
    open_index: usize,
    python: bool,
    angle_cache: &mut HashMap<usize, Option<usize>>,
    parse_budget: &mut usize,
) -> SinkCall<'a> {
    let Some((start, end)) = group_bounds(code, open_index + 4) else {
        return SinkCall {
            severity: "medium",
            operation: "read",
            operands: code,
            raw_operands: raw,
            marker_offset: open_index,
            operand_start: 0,
            operand_end: code.len(),
        };
    };
    let bounds = arg_bounds_with_cache(code, start, end, !python, angle_cache, parse_budget);
    // Bind file= and mode= by keyword so argument order does not matter;
    // positional defaults remain the first and second arguments. The keyword
    // name is excluded from the path operand so it cannot match a tracked
    // identifier.
    let mut file_arg = bounds.first().copied();
    let mut mode_arg = bounds.get(1).copied();
    let mut mode_is_keyword = false;
    for &(argument_start, argument_end) in &bounds {
        let leading = code[argument_start..argument_end].len()
            - code[argument_start..argument_end].trim_start().len();
        let body_start = argument_start + leading;
        let name = identifier_prefix(&code[body_start..argument_end]);
        if name.is_empty() {
            continue;
        }
        let after_name = &code[body_start + name.len()..argument_end];
        let trimmed_after = after_name.trim_start();
        if !trimmed_after.starts_with('=') {
            continue;
        }
        let value_start = body_start + name.len() + (after_name.len() - trimmed_after.len()) + 1;
        if name == "file" {
            file_arg = Some((value_start, argument_end));
        } else if name == "mode" {
            mode_arg = Some((body_start, argument_end));
            mode_is_keyword = true;
        }
    }
    let mode = mode_arg
        .and_then(|(argument_start, argument_end)| {
            let raw_argument = &raw[argument_start..argument_end];
            let value = if mode_is_keyword {
                let separator = raw_argument.find('=')?;
                &raw_argument[separator + 1..]
            } else {
                raw_argument
            };
            quoted_value(value.trim())
        })
        .unwrap_or_default();
    let write_mode =
        mode.contains('w') || mode.contains('a') || mode.contains('x') || mode.contains('+');
    let (severity, operation) = if write_mode {
        ("high", "write")
    } else {
        ("medium", "read")
    };
    let operands = file_arg
        .map(|(argument_start, argument_end)| &code[argument_start..argument_end])
        .unwrap_or("");
    let raw_operands = file_arg
        .map(|(argument_start, argument_end)| &raw[argument_start..argument_end])
        .unwrap_or("");
    let (operand_start, operand_end) = file_arg.unwrap_or((0, 0));
    SinkCall {
        severity,
        operation,
        operands,
        raw_operands,
        marker_offset: open_index,
        operand_start,
        operand_end,
    }
}

fn path_arg_range(marker: &str, arg_count: usize, all: bool) -> (usize, usize) {
    const TWO_PATH: &[&str] = &[
        "os.Rename(",
        "os.rename(",
        "os.replace(",
        "shutil.move(",
        "shutil.copy(",
        "shutil.copyfile(",
        "os.link(",
        "os.symlink(",
    ];
    if all {
        return (0, arg_count);
    }
    if marker == "ServeFile(" {
        return (2, 1);
    }
    if TWO_PATH.contains(&marker) {
        return (0, 2.min(arg_count));
    }
    (0, 1.min(arg_count))
}

fn operand_span(bounds: &[(usize, usize)], first: usize, count: usize) -> Option<(usize, usize)> {
    if count == 0 || bounds.len() <= first {
        return None;
    }
    let last = (first + count - 1).min(bounds.len() - 1);
    Some((bounds[first].0, bounds[last].1))
}

fn group_bounds(code: &str, open: usize) -> Option<(usize, usize)> {
    let bytes = code.as_bytes();
    let mut depth = 0usize;
    let mut index = open;
    while index < bytes.len() {
        match bytes[index] {
            b'(' => depth += 1,
            b')' => {
                depth -= 1;
                if depth == 0 {
                    return Some((open + 1, index));
                }
            }
            _ => {}
        }
        index += 1;
    }
    None
}

// Returns the closing `>` when a `<` after an identifier or turbofish `::`
// plausibly opens a generic argument list. The close must stay inside the
// same structural group and the outer close must be followed by a call
// opener; otherwise compact JavaScript comparisons can either strand the
// parser or pair with a `>` in a later argument.
fn generic_angle_callee_end(bytes: &[u8], index: usize) -> Option<usize> {
    let mut callee_end = index;
    while callee_end > 0 && matches!(bytes[callee_end - 1], b' ' | b'\t') {
        callee_end -= 1;
    }
    (callee_end > 0 && (is_identifier_byte(bytes[callee_end - 1]) || bytes[callee_end - 1] == b':'))
        .then_some(callee_end)
}

const MAX_GENERIC_ANGLE_LOOKAHEAD: usize = 2_048;

fn generic_angle_end(bytes: &[u8], index: usize, end: usize) -> Option<usize> {
    let mut budget = MAX_GENERIC_ANGLE_LOOKAHEAD;
    generic_angle_end_budgeted(bytes, index, end, &mut budget)
}

fn generic_angle_end_budgeted(
    bytes: &[u8],
    index: usize,
    end: usize,
    budget: &mut usize,
) -> Option<usize> {
    // TypeScript permits whitespace between a callee and its type argument
    // list. Skip that whitespace for the callee check without skipping the
    // comparison validation performed on the list contents.
    let callee_end = generic_angle_callee_end(bytes, index)?;
    let turbofish =
        callee_end > 1 && bytes[callee_end - 1] == b':' && bytes[callee_end - 2] == b':';
    let mut probe = index + 1;
    while probe < end && matches!(bytes[probe], b' ' | b'\t') {
        probe += 1;
    }
    if probe >= end || (!turbofish && matches!(bytes[probe], b'"' | b'\'' | b'`')) {
        return None;
    }
    let mut angle_depth = 1usize;
    let mut group_depth = 0usize;
    let mut brace_depth = 0usize;
    let mut scan = index + 1;
    let mut conditional_type_extends = false;
    while scan < end {
        if *budget == 0 {
            return None;
        }
        *budget -= 1;
        if (turbofish && bytes[scan] == b'-' || !turbofish && bytes[scan] == b'=')
            && scan + 1 < end
            && bytes[scan + 1] == b'>'
        {
            // Rust function pointer types use `->` and TypeScript function
            // types use `=>`; neither `>` ends the outer type list.
            scan += 2;
            continue;
        }
        if !turbofish && (bytes[scan].is_ascii_alphabetic() || bytes[scan] == b'_') {
            let word_start = scan;
            while scan < end && is_identifier_byte(bytes[scan]) {
                scan += 1;
            }
            if &bytes[word_start..scan] == b"extends" {
                let mut before = word_start;
                while before > 0 && matches!(bytes[before - 1], b' ' | b'\t') {
                    before -= 1;
                }
                if before == 0 || bytes[before - 1] != b'.' {
                    conditional_type_extends = true;
                }
            }
            continue;
        }
        if !turbofish && bytes[scan] == b'-' {
            // Negative numeric literal types are unary constants when they
            // start a type argument or grouped type. A minus after another
            // type token remains subtraction-like syntax and is rejected.
            let mut before = scan;
            while before > 0 && matches!(bytes[before - 1], b' ' | b'\t') {
                before -= 1;
            }
            let unary_literal_context = before == 0
                || matches!(
                    bytes[before - 1],
                    b'<' | b',' | b'(' | b'[' | b':' | b'|' | b'&'
                );
            if unary_literal_context && scan + 1 < end && bytes[scan + 1].is_ascii_digit() {
                scan += 1;
                continue;
            }
        }
        match bytes[scan] {
            b'{' => {
                group_depth += 1;
                brace_depth += 1;
            }
            b'(' | b'[' => group_depth += 1,
            b'}' => {
                if group_depth == 0 {
                    return None;
                }
                group_depth -= 1;
                brace_depth = brace_depth.saturating_sub(1);
            }
            b')' | b']' => {
                if group_depth == 0 {
                    return None;
                }
                group_depth -= 1;
            }
            b'<' if !(turbofish && brace_depth > 0)
                && generic_angle_callee_end(bytes, scan).is_some() =>
            {
                // Nested type delimiters are part of the outer list. Inside a
                // Rust const-expression block, however, angle brackets are
                // comparisons and do not change the type-list depth.
                angle_depth += 1;
            }
            b'>' if !(turbofish && brace_depth > 0) && (group_depth == 0 || angle_depth > 1) => {
                angle_depth = angle_depth.saturating_sub(1);
                if angle_depth == 0 && group_depth == 0 {
                    let mut after = scan + 1;
                    while after < end && matches!(bytes[after], b' ' | b'\t') {
                        after += 1;
                    }
                    if after < end && bytes[after] == b'(' {
                        return Some(scan);
                    }
                    if turbofish && bytes[after..end].starts_with(b"::") {
                        // Associated functions can be qualified through a
                        // turbofish type, as in `Type::<T>::path_for(path)`.
                        let mut cursor = after + 2;
                        while cursor < end && matches!(bytes[cursor], b' ' | b'\t') {
                            cursor += 1;
                        }
                        if cursor < end
                            && (bytes[cursor].is_ascii_alphabetic() || bytes[cursor] == b'_')
                        {
                            while cursor < end && is_identifier_byte(bytes[cursor]) {
                                cursor += 1;
                            }
                            return Some(scan);
                        }
                    }
                    return None;
                }
            }
            b',' if !turbofish && group_depth == 0 && angle_depth == 1 => {
                conditional_type_extends = false;
            }
            b'?' if !turbofish && group_depth == 0 && !conditional_type_extends => return None,
            b'\n' | b'+' | b'-' | b'*' | b'/' | b'%' | b'=' | b'!' | b'^' | b'~' if !turbofish => {
                return None
            }
            _ => {}
        }
        scan += 1;
    }
    None
}

#[cfg(test)]
const MAX_ARG_BOUNDS_ANGLE_STEPS: usize = 16_384;

#[cfg(test)]
fn arg_bounds(text: &str, start: usize, end: usize, angle_nests: bool) -> Vec<(usize, usize)> {
    let mut budget = MAX_ARG_BOUNDS_ANGLE_STEPS;
    let mut angle_cache: HashMap<usize, Option<usize>> = HashMap::new();
    arg_bounds_with_cache(text, start, end, angle_nests, &mut angle_cache, &mut budget)
}

fn arg_bounds_with_cache(
    text: &str,
    start: usize,
    end: usize,
    angle_nests: bool,
    angle_cache: &mut HashMap<usize, Option<usize>>,
    parse_budget: &mut usize,
) -> Vec<(usize, usize)> {
    let bytes = text.as_bytes();
    let mut bounds = Vec::new();
    let mut depth = 0usize;
    let mut argument_start = start;
    let mut index = start;
    // Track the rightmost position already proven to have no closing '>' within
    // this slice so repeated unclosed '<' tokens cannot trigger quadratic rescans.
    let mut unclosed_angle_tail: Option<usize> = None;
    while index <= end {
        if *parse_budget == 0 {
            break;
        }
        *parse_budget -= 1;
        let byte = if index == end { b',' } else { bytes[index] };
        match byte {
            b'(' | b'[' | b'{' => depth += 1,
            b')' | b']' | b'}' => depth = depth.saturating_sub(1),
            b'<' if angle_nests => {
                let skip_unclosed = unclosed_angle_tail.is_some_and(|limit| index < limit);
                if !skip_unclosed {
                    let cached = if let Some(&entry) = angle_cache.get(&index) {
                        entry.filter(|&close| close < end)
                    } else {
                        let before = *parse_budget;
                        let step_cap = before.min(MAX_GENERIC_ANGLE_LOOKAHEAD);
                        let mut local_budget = step_cap;
                        let res = generic_angle_end_budgeted(bytes, index, end, &mut local_budget);
                        let spent = step_cap - local_budget;
                        *parse_budget = parse_budget.saturating_sub(spent);
                        angle_cache.insert(index, res);
                        if res.is_none() && local_budget == 0 {
                            unclosed_angle_tail = Some(end);
                        }
                        res
                    };
                    if let Some(close) = cached {
                        // Skip the complete type list so nested delimiters and
                        // type commas cannot affect argument splitting.
                        index = close;
                    }
                }
            }
            b',' if depth == 0 => {
                bounds.push((argument_start, index));
                argument_start = index + 1;
            }
            _ => {}
        }
        if index == end {
            break;
        }
        index += 1;
    }
    bounds
}

fn word_open_position_from(code: &str, from: usize) -> Option<usize> {
    let bytes = code.as_bytes();
    let mut search = from;
    while let Some(offset) = code[search..].find("open(").map(|found| found + search) {
        let before = if offset == 0 { b' ' } else { bytes[offset - 1] };
        if !before.is_ascii_alphanumeric() && before != b'_' && before != b':' {
            return Some(offset);
        }
        search = offset + 4;
    }
    None
}

fn describe_flow(
    operands: &str,
    raw_operands: &str,
    line: usize,
    severity: &'static str,
    operation: &str,
    tracked: &[TrackedPath],
) -> Option<ScanFinding> {
    if let Some(kind) = direct_source_kind(operands) {
        return Some(ScanFinding {
            severity,
            line,
            message: format!(
                "path traversal: an unsanitized {kind} value reaches a file {operation} \
                 at line {line} without validation, canonicalization, or an allowlist check"
            ),
        });
    }
    if let Some(name) = dotted_cli_mention(operands, raw_operands) {
        return Some(ScanFinding {
            severity,
            line,
            message: format!(
                "path traversal: unsanitized command-line argument '{name}' reaches a file \
                 {operation} at line {line} without validation, canonicalization, or an \
                 allowlist check"
            ),
        });
    }
    if let Some(variable) = tracked
        .iter()
        .find(|variable| !variable.sanitized && mentions_word(operands, &variable.name))
    {
        return Some(ScanFinding {
            severity,
            line,
            message: format!(
                "path traversal: unsanitized {} '{}' from line {} reaches a file {operation} \
                 at line {line} without validation, canonicalization, or an allowlist check",
                variable.source_kind, variable.name, variable.declared_at
            ),
        });
    }
    None
}

fn direct_source_kind(code: &str) -> Option<&'static str> {
    if PATH_SOURCE_ENV_MARKERS
        .iter()
        .any(|marker| code.contains(marker))
    {
        return Some("environment variable");
    }
    if PATH_SOURCE_CLI_MARKERS
        .iter()
        .any(|marker| code.contains(marker))
    {
        return Some("command-line argument");
    }
    if PATH_SOURCE_REQUEST_MARKERS
        .iter()
        .any(|marker| code.contains(marker))
    {
        return Some("request parameter");
    }
    None
}

fn track_user_controlled_paths(
    code: &str,
    raw: &str,
    line_number: usize,
    sanitized_line: bool,
    tracked: &mut Vec<TrackedPath>,
) {
    if let Some((targets, rhs_offset)) = parse_assignment(code) {
        let rhs = &code[rhs_offset..];
        let raw_rhs = &raw[rhs_offset..];
        if rhs.trim().is_empty() {
            // A literal-only right-hand side replaces any user-controlled
            // value the target previously held on the active control-flow path.
            tracked.retain(|variable| !targets.contains(&variable.name));
        } else {
            let mut pushed: Vec<String> = Vec::new();
            for (markers, kind) in [
                (PATH_SOURCE_ENV_MARKERS, "environment variable"),
                (PATH_SOURCE_CLI_MARKERS, "command-line argument"),
                (PATH_SOURCE_REQUEST_MARKERS, "request parameter"),
            ] {
                if markers.iter().any(|marker| rhs.contains(*marker)) {
                    for target in &targets {
                        push_tracked(target, kind, line_number, sanitized_line, tracked);
                        pushed.push(target.clone());
                    }
                }
            }
            if dotted_cli_mention(rhs, raw_rhs).is_some() {
                for target in &targets {
                    push_tracked(
                        target,
                        "command-line argument",
                        line_number,
                        sanitized_line,
                        tracked,
                    );
                    pushed.push(target.clone());
                }
            }
            for target in &targets {
                // An alias never overrides a target that just received a
                // fresh source value on this statement, so it cannot restore
                // a sanitized state the source push reset.
                if pushed.contains(target) {
                    continue;
                }
                if let Some((kind, sanitized)) = tracked
                    .iter()
                    .find(|variable| mentions_word(rhs, &variable.name))
                    .map(|variable| (variable.source_kind, variable.sanitized))
                {
                    push_tracked(
                        target,
                        kind,
                        line_number,
                        sanitized || sanitized_line,
                        tracked,
                    );
                }
            }
        }
    } else if code.contains("StringVar") {
        if let Some(name) = identifier_after_ampersand(code) {
            push_tracked(
                &name,
                "command-line argument",
                line_number,
                sanitized_line,
                tracked,
            );
        }
    }
}

fn push_tracked(
    name: &str,
    source_kind: &'static str,
    line_number: usize,
    sanitized: bool,
    tracked: &mut Vec<TrackedPath>,
) {
    if let Some(variable) = tracked.iter_mut().find(|variable| variable.name == name) {
        variable.source_kind = source_kind;
        variable.declared_at = line_number;
        variable.sanitized = sanitized;
        return;
    }
    tracked.push(TrackedPath {
        name: name.to_owned(),
        source_kind,
        declared_at: line_number,
        sanitized,
    });
}

fn track_function_parameters(
    code: &str,
    line_number: usize,
    sanitized_line: bool,
    tracked: &mut Vec<TrackedPath>,
) {
    let mut text = code.trim();
    loop {
        let mut changed = false;
        for prefix in PATH_DEFINITION_PREFIXES {
            if text.starts_with(prefix) {
                text = text[prefix.len()..].trim_start();
                changed = true;
            }
        }
        if !changed {
            break;
        }
    }
    if !PATH_DEFINITION_KEYWORDS
        .iter()
        .any(|keyword| text.starts_with(keyword))
    {
        return;
    }
    for group in paren_groups(text) {
        for part in split_top_level(group) {
            let name: String = part
                .trim()
                .chars()
                .take_while(|c| c.is_ascii_alphanumeric() || *c == '_')
                .collect();
            if !name.is_empty() && is_path_like(&name) {
                push_tracked(
                    &name,
                    "function parameter",
                    line_number,
                    sanitized_line,
                    tracked,
                );
            }
        }
    }
}

fn parse_assignment(code: &str) -> Option<(Vec<String>, usize)> {
    let mut base = code.len() - code.trim_start().len();
    let mut text = code.trim_start();
    const PREFIXES: &[&str] = &["let ", "var ", "const ", "static ", "mut ", "pub "];
    loop {
        let mut changed = false;
        for prefix in PREFIXES {
            if text.starts_with(prefix) {
                base += prefix.len();
                text = &text[prefix.len()..];
                let skipped = text.len() - text.trim_start().len();
                base += skipped;
                text = text.trim_start();
                changed = true;
            }
        }
        if !changed {
            break;
        }
    }
    let separator = if let Some(position) = text.find(":=") {
        base + position
    } else {
        let position = text.find('=')?;
        let bytes = code.as_bytes();
        let before = bytes[(base + position).saturating_sub(1)];
        let after = bytes.get(base + position + 1).copied().unwrap_or(b' ');
        if matches!(before, b'=' | b'!' | b'<' | b'>' | b':') || after == b'=' {
            return None;
        }
        base + position
    };
    let mut lhs = &code[base..separator];
    if let Some(colon) = lhs.find(':') {
        lhs = &lhs[..colon];
    }
    if lhs
        .chars()
        .any(|c| !(c.is_ascii_alphanumeric() || c == '_' || c == ',' || c == ' '))
    {
        return None;
    }
    let targets: Vec<String> = lhs
        .split([',', ' '])
        .filter(|token| {
            !token.is_empty()
                && !token.chars().all(|c| c.is_ascii_digit())
                && !PATH_ASSIGNMENT_KEYWORDS.contains(token)
        })
        .map(ToOwned::to_owned)
        .collect();
    if targets.is_empty() {
        return None;
    }
    let rhs_offset = if code[separator..].starts_with(":=") {
        separator + 2
    } else {
        separator + 1
    };
    Some((targets, rhs_offset))
}

fn dotted_cli_mention(code: &str, raw: &str) -> Option<String> {
    let bytes = code.as_bytes();
    for receiver in PATH_DOTTED_RECEIVERS {
        let mut search = 0;
        while let Some(offset) = code[search..].find(receiver).map(|found| found + search) {
            let boundary_ok = offset == 0 || !is_identifier_byte(bytes[offset - 1]);
            let rest = &code[offset + receiver.len()..];
            let attr = rest.strip_prefix('.').map(identifier_prefix).or_else(|| {
                rest.strip_prefix('[').and_then(|_| {
                    let inner = offset + receiver.len() + 1;
                    quoted_value(raw[inner..].trim_start())
                        .or_else(|| Some(identifier_prefix(&code[inner..])))
                })
            });
            if boundary_ok {
                if let Some(name) = attr {
                    return Some(name);
                }
            }
            search = offset + receiver.len();
        }
    }
    None
}

fn identifier_prefix(text: &str) -> String {
    text.chars()
        .take_while(|c| c.is_ascii_alphanumeric() || *c == '_')
        .collect()
}

fn identifier_after_ampersand(code: &str) -> Option<String> {
    let position = code.find('&')?;
    let rest = code[position + 1..].trim_start();
    let name = identifier_prefix(rest);
    if name.is_empty() {
        None
    } else {
        Some(name)
    }
}

fn quoted_value(text: &str) -> Option<String> {
    let mut chars = text.chars();
    let quote = chars.next()?;
    if quote != '"' && quote != '\'' {
        return None;
    }
    let mut value = String::new();
    for character in chars {
        if character == quote {
            return if value.is_empty() { None } else { Some(value) };
        }
        value.push(character);
    }
    None
}

fn paren_groups(code: &str) -> Vec<&str> {
    let mut groups = Vec::new();
    let mut depth = 0usize;
    let mut start = 0usize;
    for (position, character) in code.char_indices() {
        match character {
            '(' => {
                if depth == 0 {
                    start = position;
                }
                depth += 1;
            }
            ')' if depth > 0 => {
                depth -= 1;
                if depth == 0 {
                    groups.push(&code[start + 1..position]);
                }
            }
            _ => {}
        }
    }
    groups
}

fn split_top_level(group: &str) -> Vec<String> {
    let mut parts = Vec::new();
    let mut current = String::new();
    let mut depth = 0usize;
    for character in group.chars() {
        match character {
            '(' | '[' | '<' | '{' => {
                depth += 1;
                current.push(character);
            }
            ')' | ']' | '>' | '}' => {
                depth = depth.saturating_sub(1);
                current.push(character);
            }
            ',' if depth == 0 => {
                parts.push(current.clone());
                current.clear();
            }
            _ => current.push(character),
        }
    }
    parts.push(current);
    parts
}

fn is_path_like(name: &str) -> bool {
    name.split(['_', '-', '.', '/', ' '])
        .any(|segment| PATH_LIKE_NAMES.contains(&segment))
}

fn mentions_word(code: &str, name: &str) -> bool {
    if name.is_empty() {
        return false;
    }
    let bytes = code.as_bytes();
    let mut search = 0;
    while let Some(offset) = code[search..].find(name).map(|found| found + search) {
        let end = offset + name.len();
        let before_ok = offset == 0 || !is_identifier_byte(bytes[offset - 1]);
        let after_ok = end == code.len() || !is_identifier_byte(bytes[end]);
        if before_ok && after_ok {
            return true;
        }
        search = offset + 1;
    }
    false
}

fn is_identifier_byte(byte: u8) -> bool {
    byte.is_ascii_alphanumeric() || byte == b'_'
}

fn python_plain_import(rest: &str) -> bool {
    if rest.contains(['\"', '\'']) || rest.contains(['(', ')']) {
        return false;
    }
    rest.split(',').any(|part| {
        let words: Vec<&str> = part.split_whitespace().collect();
        let module = words.first().copied().unwrap_or("");
        !module.is_empty()
            && module
                .chars()
                .all(|ch| ch.is_ascii_alphanumeric() || matches!(ch, '_' | '.'))
            && (words.len() == 1
                || (words.len() == 3
                    && words[1] == "as"
                    && !words[2].is_empty()
                    && words[2]
                        .chars()
                        .all(|ch| ch.is_ascii_alphanumeric() || ch == '_')))
    })
}

fn javascript_split_import_continuation(lines: &[&str], import_line: usize) -> bool {
    let Some(mut line_index) = lines
        .iter()
        .enumerate()
        .skip(import_line + 1)
        .find(|(_, line)| !line.trim().is_empty())
        .map(|(index, _)| index)
    else {
        return false;
    };
    let mut statement = lines[line_index].trim().to_owned();
    while statement.ends_with('\\') && line_index + 1 < lines.len() {
        statement.pop();
        line_index += 1;
        statement.push_str(lines[line_index].trim());
    }
    statement
        .strip_prefix("from ")
        .is_some_and(|rest| !rest.contains(" import"))
}

fn looks_like_python(masked: &str, uncommented: &str) -> bool {
    looks_like_python_with_weak_signals(masked, uncommented, true)
}

fn looks_like_python_strong(masked: &str, uncommented: &str) -> bool {
    looks_like_python_with_weak_signals(masked, uncommented, false)
}

fn looks_like_python_with_weak_signals(
    masked: &str,
    uncommented: &str,
    include_weak: bool,
) -> bool {
    (masked.lines().any(|line| {
        let trimmed = line.trim_start();
        [
            "def ",
            "async def ",
            "elif ",
            "raise ",
            "with ",
            "async with ",
        ]
        .iter()
        .any(|keyword| trimmed.starts_with(keyword))
    }) || (include_weak
        && ["print(", "self.", "lambda "]
            .iter()
            .any(|signal| masked.contains(signal))))
        || masked
            .lines()
            .zip(uncommented.lines())
            .any(|(masked_line, uncommented_line)| {
                let lower = uncommented_line.trim_start().to_ascii_lowercase();
                !masked_line.trim_start().is_empty()
                    && ["f\"\"\"", "f'''", "fr\"\"\"", "fr'''", "rf\"\"\"", "rf'''"]
                        .iter()
                        .any(|prefix| lower.starts_with(prefix))
            })
        || {
            let uncommented_lines: Vec<&str> = uncommented.lines().collect();
            masked
                .lines()
                .enumerate()
                .zip(uncommented_lines.iter().copied())
                .any(|((line_index, masked_line), uncommented_line)| {
                    let trimmed = masked_line.trim_start();
                    if trimmed.starts_with("import ") {
                        let raw = uncommented_line.trim_start();
                        return raw.strip_prefix("import ").is_some_and(python_plain_import)
                            && !javascript_split_import_continuation(
                                &uncommented_lines,
                                line_index,
                            );
                    }
                    let Some(rest) = trimmed.strip_prefix("from ") else {
                        return false;
                    };
                    rest.split_once(" import").is_some_and(|(module, names)| {
                        !module.trim().is_empty()
                            && (names.starts_with('(')
                                || names
                                    .strip_prefix(|ch: char| ch.is_whitespace())
                                    .is_some_and(|names| !names.trim().is_empty()))
                    })
                })
        }
}

fn has_rust_path_evidence(source: &str) -> bool {
    let mut identifier_before_separator = false;
    for (index, &byte) in source.as_bytes().iter().enumerate() {
        if byte == b':'
            && source.as_bytes().get(index + 1) == Some(&b':')
            && identifier_before_separator
        {
            let mut next = index + 2;
            while source
                .as_bytes()
                .get(next)
                .is_some_and(|byte| byte.is_ascii_whitespace())
            {
                next += 1;
            }
            if source
                .as_bytes()
                .get(next)
                .is_some_and(|byte| byte.is_ascii_alphabetic() || *byte == b'_')
            {
                return true;
            }
        }
        if is_identifier_byte(byte) {
            identifier_before_separator = true;
        } else if byte == b'\n' || !byte.is_ascii_whitespace() {
            identifier_before_separator = false;
        }
    }
    false
}

fn has_rust_declaration_evidence(source: &str) -> bool {
    source.contains("&'")
        || source.contains("let mut")
        || source.lines().any(|line| {
            let trimmed = line.trim_start();
            trimmed.starts_with("impl ")
                || trimmed.starts_with("impl<")
                || trimmed.starts_with("pub(crate)")
                || [
                    "fn ",
                    "async fn ",
                    "unsafe fn ",
                    "async unsafe fn ",
                    "pub fn ",
                    "pub async fn ",
                    "pub unsafe fn ",
                    "pub async unsafe fn ",
                    "pub(crate) fn ",
                    "pub(crate) async fn ",
                    "pub(crate) unsafe fn ",
                    "pub(crate) async unsafe fn ",
                ]
                .iter()
                .filter_map(|prefix| trimmed.strip_prefix(prefix))
                .any(|rest| {
                    let mut chars = rest.chars();
                    chars
                        .next()
                        .is_some_and(|first| first.is_ascii_alphabetic() || first == '_')
                        && rest
                            .chars()
                            .find(|ch| !(ch.is_ascii_alphanumeric() || *ch == '_'))
                            .is_some_and(|next| next == '(' || next == '<')
                })
        })
}

// Backticks in Go are raw string delimiters, never JavaScript templates, so
// ${...} inside them stays masked literal text. Detection requires Go-specific
// declaration or assignment syntax: JavaScript dynamic imports can use the
// same import-plus-parenthesis spelling as a Go import declaration.
fn looks_like_go(source: &str) -> bool {
    source.contains(":=")
        || source.lines().any(|line| {
            let trimmed = line.trim_start();
            trimmed.starts_with("func ") || trimmed.starts_with("package ")
        })
}

// JavaScript and TypeScript need regular-expression and full single-quoted
// string lexing. Keep those rules away from Rust, where the same apostrophe
// syntax represents lifetimes and labels.
fn looks_like_javascript(source: &str) -> bool {
    if ["fn ", "pub ", "::", "&'", "let mut"]
        .iter()
        .any(|signal| source.contains(signal))
        || source.lines().any(|line| {
            let trimmed = line.trim_start();
            trimmed.starts_with("impl ") || trimmed.starts_with("impl<")
        })
    {
        return false;
    }
    [
        "=>",
        "function ",
        "require(",
        "export ",
        "node:",
        "process.argv",
        "writeFileSync(",
        "readFileSync(",
        "writeFile(",
        "readFile(",
        "promises.writeFile(",
        "promises.readFile(",
        "createWriteStream(",
        "createReadStream(",
    ]
    .iter()
    .any(|signal| source.contains(signal))
        || source.lines().any(|line| {
            let trimmed = line.trim_start();
            (trimmed.starts_with("import ") && trimmed.contains(" from "))
                || ["const ", "let ", "var "]
                    .iter()
                    .any(|prefix| trimmed.starts_with(prefix) && trimmed.contains('='))
        })
}

#[derive(Clone, Copy, PartialEq)]
enum MaskState {
    Normal,
    LineComment,
    BlockComment,
    DoubleQuoted {
        triple: bool,
    },
    SingleQuoted {
        triple: bool,
    },
    Fstring {
        quote: u8,
        triple: bool,
        in_expr: bool,
        expr_depth: usize,
    },
    // Backtick span. Literal text stays masked (Go raw strings and the
    // literal parts of JavaScript templates), but ${...} interpolation
    // expressions are kept visible because they are executable code whose
    // value can reach a sink. Escaped backticks and dollar signs stay
    // literal, and quoted strings inside an interpolation are masked so a
    // quoted brace cannot end the expression early and quoted text is never
    // scanned as code.
    Backticked {
        in_expr: bool,
        expr_depth: usize,
        expr_quote: u8,
    },
}

fn push_literal_byte(
    masked: &mut Vec<u8>,
    uncommented: &mut Vec<u8>,
    byte: u8,
    hide_uncommented: bool,
) {
    let blank = if byte == b'\n' { byte } else { b' ' };
    masked.push(blank);
    uncommented.push(if hide_uncommented { blank } else { byte });
}

fn push_visible_byte(masked: &mut Vec<u8>, uncommented: &mut Vec<u8>, byte: u8) {
    masked.push(byte);
    uncommented.push(byte);
}

fn mask_js_string(
    bytes: &[u8],
    start: usize,
    masked: &mut Vec<u8>,
    uncommented: &mut Vec<u8>,
) -> usize {
    let quote = bytes[start];
    push_literal_byte(masked, uncommented, quote, false);
    let mut index = start + 1;
    while index < bytes.len() {
        let byte = bytes[index];
        if byte == b'\\' && index + 1 < bytes.len() {
            push_literal_byte(masked, uncommented, byte, false);
            push_literal_byte(masked, uncommented, bytes[index + 1], false);
            index += 2;
            if bytes[index - 1] == b'\r' && index < bytes.len() && bytes[index] == b'\n' {
                // A backslash before CRLF is one line continuation, not an
                // escape followed by a bare LF that terminates the string.
                push_literal_byte(masked, uncommented, bytes[index], false);
                index += 1;
            }
            continue;
        }
        push_literal_byte(masked, uncommented, byte, false);
        index += 1;
        if byte == quote || byte == b'\n' {
            break;
        }
    }
    index
}

fn mask_js_line_comment(
    bytes: &[u8],
    start: usize,
    masked: &mut Vec<u8>,
    uncommented: &mut Vec<u8>,
) -> usize {
    let mut index = start;
    while index < bytes.len() {
        let byte = bytes[index];
        push_literal_byte(masked, uncommented, byte, true);
        index += 1;
        if byte == b'\n' {
            break;
        }
    }
    index
}

fn mask_js_block_comment(
    bytes: &[u8],
    start: usize,
    masked: &mut Vec<u8>,
    uncommented: &mut Vec<u8>,
) -> usize {
    push_literal_byte(masked, uncommented, bytes[start], true);
    push_literal_byte(masked, uncommented, bytes[start + 1], true);
    let mut index = start + 2;
    while index < bytes.len() {
        let byte = bytes[index];
        push_literal_byte(masked, uncommented, byte, true);
        index += 1;
        if byte == b'*' && index < bytes.len() && bytes[index] == b'/' {
            push_literal_byte(masked, uncommented, bytes[index], true);
            index += 1;
            break;
        }
    }
    index
}

fn js_regex_end(bytes: &[u8], start: usize) -> Option<usize> {
    // In a position where JavaScript grammar expects an operand, a slash can
    // only start a regex in valid source. Consume through its closing slash;
    // malformed input is conservatively treated as literal text through the
    // line end so the caller always advances instead of retrying overlapping
    // lookahead at later slashes.
    let mut index = start + 1;
    let mut escaped = false;
    let mut in_class = false;
    while index < bytes.len() {
        let byte = bytes[index];
        if byte == b'\n' {
            return Some(index);
        }
        if escaped {
            escaped = false;
        } else if byte == b'\\' {
            escaped = true;
        } else if byte == b'[' {
            in_class = true;
        } else if byte == b']' {
            in_class = false;
        } else if byte == b'/' && !in_class {
            index += 1;
            while index < bytes.len() && is_identifier_byte(bytes[index]) {
                index += 1;
            }
            return Some(index);
        }
        index += 1;
    }
    Some(bytes.len())
}

fn js_regex_prefix_keyword(word: &[u8]) -> bool {
    const KEYWORDS: &[&[u8]] = &[
        b"await",
        b"case",
        b"delete",
        b"do",
        b"else",
        b"in",
        b"instanceof",
        b"new",
        b"return",
        b"throw",
        b"typeof",
        b"void",
        b"yield",
    ];
    KEYWORDS.contains(&word)
}

fn js_single_string_len(bytes: &[u8], start: usize) -> Option<usize> {
    if bytes.get(start).copied() != Some(b'\'') {
        return None;
    }
    let mut index = start + 1;
    while index < bytes.len() {
        match bytes[index] {
            b'\\' if index + 1 < bytes.len() => {
                index += 2;
                if bytes[index - 1] == b'\r' && index < bytes.len() && bytes[index] == b'\n' {
                    index += 1;
                }
            }
            b'\n' => return None,
            b'\'' => return Some(index + 1 - start),
            _ => index += 1,
        }
    }
    None
}

fn js_function_declaration_context(bytes: &[u8], word_start: usize) -> bool {
    let mut before = word_start;
    let mut crossed_newline = false;
    while before > 0 && bytes[before - 1].is_ascii_whitespace() {
        crossed_newline |= bytes[before - 1] == b'\n';
        before -= 1;
    }
    if before == 0 {
        return true;
    }
    let previous = bytes[before - 1];
    if matches!(previous, b';' | b'{' | b'}') {
        return true;
    }
    if is_identifier_byte(previous) {
        let mut prior_start = before - 1;
        while prior_start > 0 && is_identifier_byte(bytes[prior_start - 1]) {
            prior_start -= 1;
        }
        match &bytes[prior_start..before] {
            b"export" | b"default" => return true,
            b"async" if crossed_newline => return true,
            b"async" => return js_function_declaration_context(bytes, prior_start),
            _ => {}
        }
    }
    if crossed_newline {
        return !matches!(
            previous,
            b'=' | b'('
                | b'['
                | b','
                | b':'
                | b'?'
                | b'+'
                | b'-'
                | b'*'
                | b'/'
                | b'%'
                | b'&'
                | b'|'
                | b'^'
                | b'!'
                | b'<'
                | b'>'
                | b'.'
        );
    }
    false
}

fn js_control_paren_keyword(word: &[u8]) -> bool {
    matches!(
        word,
        b"if" | b"for" | b"while" | b"switch" | b"catch" | b"with" | b"function"
    )
}

fn js_block_prefix_keyword(word: &[u8]) -> bool {
    matches!(word, b"else" | b"do" | b"try" | b"finally")
}

#[derive(Clone, Copy)]
enum JsTemplateContext {
    Template,
    Interpolation {
        depth: usize,
        expecting_operand: bool,
        after_dot: bool,
        control_before_paren: bool,
        block_expected: bool,
    },
}

// Masks a JavaScript template literal beginning at `start`. Literal template
// text is not executable and stays hidden; interpolation expressions remain
// visible. Templates and interpolations nest through an explicit heap stack,
// so pathological nesting cannot exhaust the worker's call stack. Braces count
// only in executable tokens; strings, comments, regular expressions, and
// nested template text are tokenized so their braces cannot close an outer
// interpolation. The return value is the byte after the closing backtick, or
// EOF when unterminated.
fn mask_js_template(
    bytes: &[u8],
    start: usize,
    masked: &mut Vec<u8>,
    uncommented: &mut Vec<u8>,
) -> usize {
    push_literal_byte(masked, uncommented, bytes[start], false);
    let mut index = start + 1;
    let mut contexts = vec![JsTemplateContext::Template];
    let mut paren_stacks: Vec<Vec<bool>> = vec![Vec::new()];
    let mut brace_stacks: Vec<Vec<bool>> = vec![Vec::new()];
    while index < bytes.len() {
        let byte = bytes[index];
        match contexts
            .last()
            .copied()
            .unwrap_or(JsTemplateContext::Template)
        {
            JsTemplateContext::Template => {
                if byte == b'\\' && index + 1 < bytes.len() {
                    push_literal_byte(masked, uncommented, byte, false);
                    push_literal_byte(masked, uncommented, bytes[index + 1], false);
                    index += 2;
                } else if byte == b'`' {
                    push_literal_byte(masked, uncommented, byte, false);
                    index += 1;
                    contexts.pop();
                    paren_stacks.pop();
                    brace_stacks.pop();
                    if contexts.is_empty() {
                        return index;
                    }
                } else if byte == b'$' && index + 1 < bytes.len() && bytes[index + 1] == b'{' {
                    masked.extend_from_slice(b"${");
                    uncommented.extend_from_slice(b"${");
                    index += 2;
                    contexts.push(JsTemplateContext::Interpolation {
                        depth: 1,
                        expecting_operand: true,
                        after_dot: false,
                        control_before_paren: false,
                        block_expected: false,
                    });
                    paren_stacks.push(Vec::new());
                    brace_stacks.push(Vec::new());
                } else {
                    push_literal_byte(masked, uncommented, byte, false);
                    index += 1;
                }
            }
            JsTemplateContext::Interpolation {
                mut depth,
                mut expecting_operand,
                mut after_dot,
                mut control_before_paren,
                mut block_expected,
            } => {
                let mut push_nested_template = false;
                let mut close_interpolation = false;
                if byte == b'/' && index + 1 < bytes.len() && bytes[index + 1] == b'/' {
                    index = mask_js_line_comment(bytes, index, masked, uncommented);
                } else if byte == b'/' && index + 1 < bytes.len() && bytes[index + 1] == b'*' {
                    index = mask_js_block_comment(bytes, index, masked, uncommented);
                } else if byte == b'"' || byte == b'\'' {
                    index = mask_js_string(bytes, index, masked, uncommented);
                    expecting_operand = false;
                    after_dot = false;
                    control_before_paren = false;
                    block_expected = false;
                } else if byte == b'`' {
                    push_literal_byte(masked, uncommented, byte, false);
                    index += 1;
                    expecting_operand = false;
                    after_dot = false;
                    control_before_paren = false;
                    block_expected = false;
                    push_nested_template = true;
                } else if byte == b'/' {
                    if expecting_operand {
                        if let Some(end) = js_regex_end(bytes, index) {
                            while index < end {
                                push_literal_byte(masked, uncommented, bytes[index], false);
                                index += 1;
                            }
                            expecting_operand = false;
                        } else {
                            push_visible_byte(masked, uncommented, byte);
                            index += 1;
                            expecting_operand = true;
                        }
                    } else {
                        push_visible_byte(masked, uncommented, byte);
                        index += 1;
                        expecting_operand = true;
                    }
                    after_dot = false;
                    control_before_paren = false;
                    block_expected = false;
                } else if matches!(byte, b'+' | b'-')
                    && index + 1 < bytes.len()
                    && bytes[index + 1] == byte
                {
                    // ++ and -- are single tokens. In postfix position the
                    // preceding value is complete, so a following slash remains
                    // division rather than becoming a regular-expression opener.
                    push_visible_byte(masked, uncommented, byte);
                    push_visible_byte(masked, uncommented, bytes[index + 1]);
                    index += 2;
                    after_dot = false;
                    control_before_paren = false;
                    block_expected = false;
                } else if byte.is_ascii_alphabetic() || byte == b'_' || byte == b'$' {
                    let word_start = index;
                    while index < bytes.len()
                        && (is_identifier_byte(bytes[index]) || bytes[index] == b'$')
                    {
                        push_visible_byte(masked, uncommented, bytes[index]);
                        index += 1;
                    }
                    let property_name = after_dot;
                    after_dot = false;
                    let control_keyword = js_control_paren_keyword(&bytes[word_start..index]);
                    let for_await = control_before_paren && &bytes[word_start..index] == b"await";
                    control_before_paren = !property_name && (control_keyword || for_await);
                    block_expected =
                        !property_name && js_block_prefix_keyword(&bytes[word_start..index]);
                    expecting_operand =
                        !property_name && js_regex_prefix_keyword(&bytes[word_start..index]);
                } else if byte == b'=' && index + 1 < bytes.len() && bytes[index + 1] == b'>' {
                    push_visible_byte(masked, uncommented, byte);
                    push_visible_byte(masked, uncommented, bytes[index + 1]);
                    index += 2;
                    expecting_operand = true;
                    after_dot = false;
                    control_before_paren = false;
                    block_expected = true;
                } else if byte.is_ascii_digit() {
                    while index < bytes.len() && bytes[index].is_ascii_digit() {
                        push_visible_byte(masked, uncommented, bytes[index]);
                        index += 1;
                    }
                    expecting_operand = false;
                    after_dot = false;
                    control_before_paren = false;
                    block_expected = false;
                } else {
                    let next_expecting = match byte {
                        b' ' | b'\t' | b'\r' | b'\n' => expecting_operand,
                        b'{' => {
                            depth += 1;
                            if let Some(braces) = brace_stacks.last_mut() {
                                braces.push(block_expected);
                            }
                            after_dot = false;
                            control_before_paren = false;
                            block_expected = false;
                            true
                        }
                        b'}' => {
                            depth = depth.saturating_sub(1);
                            let closed_block = brace_stacks
                                .last_mut()
                                .and_then(|braces| braces.pop())
                                .unwrap_or(false);
                            after_dot = false;
                            control_before_paren = false;
                            block_expected = false;
                            closed_block
                        }
                        b'(' => {
                            if let Some(parens) = paren_stacks.last_mut() {
                                parens.push(control_before_paren);
                            }
                            after_dot = false;
                            control_before_paren = false;
                            block_expected = false;
                            true
                        }
                        b')' => {
                            let control_close = paren_stacks
                                .last_mut()
                                .and_then(|parens| parens.pop())
                                .unwrap_or(false);
                            after_dot = false;
                            control_before_paren = false;
                            block_expected = control_close;
                            control_close
                        }
                        b'[' => {
                            after_dot = false;
                            control_before_paren = false;
                            block_expected = false;
                            true
                        }
                        b']' => {
                            after_dot = false;
                            control_before_paren = false;
                            block_expected = false;
                            false
                        }
                        b'.' => {
                            after_dot = true;
                            control_before_paren = false;
                            block_expected = false;
                            false
                        }
                        _ => {
                            after_dot = false;
                            control_before_paren = false;
                            block_expected = false;
                            true
                        }
                    };
                    push_visible_byte(masked, uncommented, byte);
                    index += 1;
                    expecting_operand = next_expecting;
                    close_interpolation = byte == b'}' && depth == 0;
                }

                if close_interpolation {
                    contexts.pop();
                    paren_stacks.pop();
                    brace_stacks.pop();
                } else {
                    if let Some(JsTemplateContext::Interpolation {
                        depth: depth_slot,
                        expecting_operand: expecting_slot,
                        after_dot: after_dot_slot,
                        control_before_paren: control_slot,
                        block_expected: block_slot,
                    }) = contexts.last_mut()
                    {
                        *depth_slot = depth;
                        *expecting_slot = expecting_operand;
                        *after_dot_slot = after_dot;
                        *control_slot = control_before_paren;
                        *block_slot = block_expected;
                    }
                    if push_nested_template {
                        contexts.push(JsTemplateContext::Template);
                        paren_stacks.push(Vec::new());
                        brace_stacks.push(Vec::new());
                    }
                }
            }
        }
    }
    index
}

fn rust_raw_string_len(bytes: &[u8], start: usize, zero_hash: bool) -> Option<usize> {
    if start > 0 && is_identifier_byte(bytes[start - 1]) {
        return None;
    }
    let mut prefix = start;
    if matches!(bytes.get(prefix), Some(&b'b') | Some(&b'c'))
        && bytes.get(prefix + 1) == Some(&b'r')
    {
        prefix += 2;
    } else if bytes.get(prefix) == Some(&b'r') {
        prefix += 1;
    } else {
        return None;
    }
    let mut hashes = 0usize;
    while bytes.get(prefix) == Some(&b'#') {
        hashes += 1;
        prefix += 1;
    }
    if hashes == 0 && !zero_hash {
        return None;
    }
    if bytes.get(prefix) != Some(&b'\"') {
        return None;
    }
    if bytes.get(prefix + 1) == Some(&b'\"') && bytes.get(prefix + 2) == Some(&b'\"') {
        // A triple-quote opener is Python syntax; a zero-hash Rust raw
        // string cannot use that spelling as one complete valid token.
        return None;
    }
    let mut index = prefix + 1;
    while index < bytes.len() {
        if bytes[index] == b'\"'
            && index + 1 + hashes <= bytes.len()
            && bytes[index + 1..index + 1 + hashes]
                .iter()
                .all(|byte| *byte == b'#')
        {
            return Some(index + 1 + hashes - start);
        }
        index += 1;
    }
    Some(bytes.len() - start)
}

// Masks string literals and comments to spaces in `masked` and only comments
// in the second output, preserving byte offsets so both views stay aligned
// with the original source. Newlines are preserved so line numbers and
// statement assembly remain stable. Single quotes follow the detected
// language: Python treats them as string delimiters, Rust and Go only mask
// short character literals, leaving lifetimes and labels visible.
fn mask_source(
    source: &str,
    python: bool,
    go: bool,
    javascript: bool,
    zero_hash_raw_strings: bool,
) -> (String, String) {
    let bytes = source.as_bytes();
    let mut masked: Vec<u8> = Vec::with_capacity(bytes.len());
    let mut uncommented: Vec<u8> = Vec::with_capacity(bytes.len());
    let mut state = MaskState::Normal;
    let mut index = 0;
    let mut fstring_stack: Vec<(u8, bool, usize)> = Vec::new();
    // One (in_format_spec, bracket_depth) frame per open replacement field;
    // shared across nested f-strings because their fields nest. Dict and
    // set braces inside an expression count toward bracket_depth.
    let mut field_frames: Vec<(bool, usize)> = Vec::new();
    let mut js_expecting_operand = true;
    let mut js_after_dot = false;
    let mut js_control_before_paren = false;
    let mut js_function_pending = false;
    let mut js_function_pending_declaration = false;
    let mut js_block_expected = false;
    let mut js_paren_stack: Vec<(bool, Option<bool>)> = Vec::new();
    let mut js_brace_stack: Vec<bool> = Vec::new();
    while index < bytes.len() {
        let byte = bytes[index];
        match state {
            MaskState::Normal => {
                let rust_raw_width = (!python)
                    .then(|| rust_raw_string_len(bytes, index, zero_hash_raw_strings))
                    .flatten();
                if let Some(width) = rust_raw_width {
                    // Rust raw strings have no escapes and end at a quote
                    // followed by their opening number of `#` delimiters.
                    for offset in 0..width {
                        masked.push(if bytes[index + offset] == b'\n' {
                            b'\n'
                        } else {
                            b' '
                        });
                    }
                    uncommented.extend_from_slice(&bytes[index..index + width]);
                    index += width;
                } else if !python
                    && byte == b'/'
                    && index + 1 < bytes.len()
                    && bytes[index + 1] == b'/'
                {
                    masked.extend_from_slice(b"  ");
                    uncommented.extend_from_slice(b"  ");
                    index += 2;
                    state = MaskState::LineComment;
                } else if !python
                    && byte == b'/'
                    && index + 1 < bytes.len()
                    && bytes[index + 1] == b'*'
                {
                    masked.extend_from_slice(b"  ");
                    uncommented.extend_from_slice(b"  ");
                    index += 2;
                    state = MaskState::BlockComment;
                } else if javascript && byte == b'/' && js_expecting_operand {
                    if let Some(end) = js_regex_end(bytes, index) {
                        while index < end {
                            push_literal_byte(&mut masked, &mut uncommented, bytes[index], false);
                            index += 1;
                        }
                    } else {
                        masked.push(byte);
                        uncommented.push(byte);
                        index += 1;
                    }
                    js_expecting_operand = false;
                    js_after_dot = false;
                    js_control_before_paren = false;
                    js_block_expected = false;
                } else if byte == b'#' {
                    masked.push(b' ');
                    uncommented.push(b' ');
                    index += 1;
                    state = MaskState::LineComment;
                } else if byte == b'"' {
                    // Adjacent triple quotes are not a valid string/token
                    // sequence in JavaScript, Go, or Rust outside literal
                    // content, so recognizing them here is safe even before
                    // Python has been selected.
                    let triple = bytes[index..].starts_with(b"\"\"\"");
                    let width = if triple { 3 } else { 1 };
                    masked.extend(std::iter::repeat_n(b' ', width));
                    uncommented.extend_from_slice(&bytes[index..index + width]);
                    index += width;
                    js_expecting_operand = false;
                    js_after_dot = false;
                    js_control_before_paren = false;
                    js_block_expected = false;
                    state = if python && fstring_prefixed(bytes, index - width) {
                        MaskState::Fstring {
                            quote: b'"',
                            triple,
                            in_expr: false,
                            expr_depth: 0,
                        }
                    } else {
                        MaskState::DoubleQuoted { triple }
                    };
                } else if byte == b'\'' {
                    let triple = bytes[index..].starts_with(b"'''");
                    if triple {
                        masked.extend_from_slice(b"   ");
                        uncommented.extend_from_slice(&bytes[index..index + 3]);
                        index += 3;
                        state = if python && fstring_prefixed(bytes, index - 3) {
                            MaskState::Fstring {
                                quote: b'\'',
                                triple: true,
                                in_expr: false,
                                expr_depth: 0,
                            }
                        } else {
                            MaskState::SingleQuoted { triple: true }
                        };
                    } else if python {
                        masked.push(b' ');
                        uncommented.push(byte);
                        index += 1;
                        state = if fstring_prefixed(bytes, index - 1) {
                            MaskState::Fstring {
                                quote: b'\'',
                                triple: false,
                                in_expr: false,
                                expr_depth: 0,
                            }
                        } else {
                            MaskState::SingleQuoted { triple: false }
                        };
                    } else {
                        let width = char_literal_len(&bytes[index..]).or_else(|| {
                            javascript
                                .then(|| js_single_string_len(bytes, index))
                                .flatten()
                        });
                        match width {
                            Some(width) => {
                                for offset in 0..width {
                                    masked.push(if bytes[index + offset] == b'\n' {
                                        b'\n'
                                    } else {
                                        b' '
                                    });
                                }
                                uncommented.extend_from_slice(&bytes[index..index + width]);
                                index += width;
                                js_expecting_operand = false;
                                js_after_dot = false;
                                js_control_before_paren = false;
                                js_block_expected = false;
                            }
                            None => {
                                masked.push(byte);
                                uncommented.push(byte);
                                index += 1;
                            }
                        }
                    }
                } else if byte == b'`' {
                    if go {
                        masked.push(b' ');
                        uncommented.push(byte);
                        index += 1;
                        state = MaskState::Backticked {
                            in_expr: false,
                            expr_depth: 0,
                            expr_quote: 0,
                        };
                    } else {
                        index = mask_js_template(bytes, index, &mut masked, &mut uncommented);
                        js_expecting_operand = false;
                        js_after_dot = false;
                        js_control_before_paren = false;
                        js_block_expected = false;
                    }
                } else if javascript && (byte.is_ascii_alphabetic() || byte == b'_' || byte == b'$')
                {
                    let word_start = index;
                    while index < bytes.len()
                        && (is_identifier_byte(bytes[index]) || bytes[index] == b'$')
                    {
                        push_visible_byte(&mut masked, &mut uncommented, bytes[index]);
                        index += 1;
                    }
                    let property_name = js_after_dot;
                    js_after_dot = false;
                    let control_keyword = js_control_paren_keyword(&bytes[word_start..index]);
                    let for_await =
                        js_control_before_paren && &bytes[word_start..index] == b"await";
                    let function_name = js_function_pending && !control_keyword;
                    js_control_before_paren =
                        !property_name && (control_keyword || for_await || function_name);
                    if &bytes[word_start..index] == b"function" {
                        js_function_pending = true;
                        js_function_pending_declaration =
                            js_function_declaration_context(&uncommented, word_start);
                    }
                    js_block_expected =
                        !property_name && js_block_prefix_keyword(&bytes[word_start..index]);
                    js_expecting_operand =
                        !property_name && js_regex_prefix_keyword(&bytes[word_start..index]);
                } else if javascript && byte.is_ascii_digit() {
                    while index < bytes.len() && bytes[index].is_ascii_digit() {
                        push_visible_byte(&mut masked, &mut uncommented, bytes[index]);
                        index += 1;
                    }
                    js_expecting_operand = false;
                    js_after_dot = false;
                    js_control_before_paren = false;
                    js_block_expected = false;
                } else if javascript
                    && matches!(byte, b'+' | b'-')
                    && index + 1 < bytes.len()
                    && bytes[index + 1] == byte
                {
                    // Preserve the prior operand state: prefix ++/-- still
                    // expects its operand, while postfix ++/-- completes one.
                    push_visible_byte(&mut masked, &mut uncommented, byte);
                    push_visible_byte(&mut masked, &mut uncommented, bytes[index + 1]);
                    index += 2;
                    js_after_dot = false;
                    js_control_before_paren = false;
                    js_block_expected = false;
                } else if javascript
                    && byte == b'='
                    && index + 1 < bytes.len()
                    && bytes[index + 1] == b'>'
                {
                    push_visible_byte(&mut masked, &mut uncommented, byte);
                    push_visible_byte(&mut masked, &mut uncommented, bytes[index + 1]);
                    index += 2;
                    js_expecting_operand = true;
                    js_after_dot = false;
                    js_control_before_paren = false;
                    js_block_expected = true;
                } else {
                    masked.push(byte);
                    uncommented.push(byte);
                    index += 1;
                    if javascript {
                        let next_expecting = match byte {
                            b' ' | b'\t' | b'\r' | b'\n' => js_expecting_operand,
                            b'{' => {
                                js_brace_stack.push(js_block_expected);
                                js_after_dot = false;
                                js_control_before_paren = false;
                                js_block_expected = false;
                                true
                            }
                            b'}' => {
                                let closed_block = js_brace_stack.pop().unwrap_or(false);
                                js_after_dot = false;
                                js_control_before_paren = false;
                                js_block_expected = false;
                                closed_block
                            }
                            b'(' => {
                                let function_declaration =
                                    js_function_pending.then_some(js_function_pending_declaration);
                                js_paren_stack
                                    .push((js_control_before_paren, function_declaration));
                                js_function_pending = false;
                                js_after_dot = false;
                                js_control_before_paren = false;
                                js_block_expected = false;
                                true
                            }
                            b')' => {
                                let (control_close, function_declaration) =
                                    js_paren_stack.pop().unwrap_or((false, None));
                                js_after_dot = false;
                                js_control_before_paren = false;
                                js_block_expected = function_declaration.unwrap_or(control_close);
                                control_close
                            }
                            b'[' => {
                                js_after_dot = false;
                                js_control_before_paren = false;
                                js_block_expected = false;
                                true
                            }
                            b']' => {
                                js_after_dot = false;
                                js_control_before_paren = false;
                                js_block_expected = false;
                                false
                            }
                            b'.' => {
                                js_after_dot = true;
                                js_control_before_paren = false;
                                js_block_expected = false;
                                false
                            }
                            b'!' => {
                                // Prefix negation still expects an operand,
                                // while TypeScript's postfix non-null assertion
                                // completes one. The prior operand state
                                // distinguishes the two uses.
                                js_after_dot = false;
                                js_control_before_paren = false;
                                js_block_expected = false;
                                js_expecting_operand
                            }
                            _ => {
                                js_after_dot = false;
                                js_control_before_paren = false;
                                js_block_expected = false;
                                true
                            }
                        };
                        js_expecting_operand = next_expecting;
                    }
                }
            }
            MaskState::LineComment => {
                if byte == b'\n' {
                    masked.push(byte);
                    uncommented.push(byte);
                    state = MaskState::Normal;
                } else {
                    masked.push(b' ');
                    uncommented.push(b' ');
                }
                index += 1;
            }
            MaskState::BlockComment => {
                if byte == b'*' && index + 1 < bytes.len() && bytes[index + 1] == b'/' {
                    masked.extend_from_slice(b"  ");
                    uncommented.extend_from_slice(b"  ");
                    index += 2;
                    state = MaskState::Normal;
                } else {
                    let blank = if byte == b'\n' { byte } else { b' ' };
                    masked.push(blank);
                    uncommented.push(blank);
                    index += 1;
                }
            }
            MaskState::DoubleQuoted { triple } => {
                if triple {
                    if bytes[index..].starts_with(b"\"\"\"") {
                        masked.extend_from_slice(b"   ");
                        uncommented.extend_from_slice(b"   ");
                        index += 3;
                        state = MaskState::Normal;
                    } else {
                        masked.push(if byte == b'\n' { byte } else { b' ' });
                        uncommented.push(byte);
                        index += 1;
                    }
                } else if byte == b'\\' && index + 1 < bytes.len() {
                    masked.push(b' ');
                    masked.push(if bytes[index + 1] == b'\n' {
                        b'\n'
                    } else {
                        b' '
                    });
                    uncommented.push(byte);
                    uncommented.push(bytes[index + 1]);
                    index += 2;
                    if bytes[index - 1] == b'\r' && index < bytes.len() && bytes[index] == b'\n' {
                        masked.push(b'\n');
                        uncommented.push(bytes[index]);
                        index += 1;
                    }
                } else if byte == b'"' {
                    masked.push(b' ');
                    uncommented.push(byte);
                    index += 1;
                    state = MaskState::Normal;
                } else if byte == b'\n' {
                    masked.push(byte);
                    uncommented.push(byte);
                    index += 1;
                    state = MaskState::Normal;
                } else {
                    masked.push(b' ');
                    uncommented.push(byte);
                    index += 1;
                }
            }
            MaskState::SingleQuoted { triple } => {
                if triple {
                    if bytes[index..].starts_with(b"'''") {
                        masked.extend_from_slice(b"   ");
                        uncommented.extend_from_slice(b"   ");
                        index += 3;
                        state = MaskState::Normal;
                    } else {
                        masked.push(if byte == b'\n' { byte } else { b' ' });
                        uncommented.push(byte);
                        index += 1;
                    }
                } else if byte == b'\\' && index + 1 < bytes.len() {
                    masked.push(b' ');
                    masked.push(if bytes[index + 1] == b'\n' {
                        b'\n'
                    } else {
                        b' '
                    });
                    uncommented.push(byte);
                    uncommented.push(bytes[index + 1]);
                    index += 2;
                    if bytes[index - 1] == b'\r' && index < bytes.len() && bytes[index] == b'\n' {
                        masked.push(b'\n');
                        uncommented.push(bytes[index]);
                        index += 1;
                    }
                } else if byte == b'\'' {
                    masked.push(b' ');
                    uncommented.push(byte);
                    index += 1;
                    state = MaskState::Normal;
                } else if byte == b'\n' {
                    masked.push(byte);
                    uncommented.push(byte);
                    index += 1;
                    state = MaskState::Normal;
                } else {
                    masked.push(b' ');
                    uncommented.push(byte);
                    index += 1;
                }
            }
            MaskState::Fstring {
                quote,
                triple,
                mut in_expr,
                mut expr_depth,
            } => {
                if in_expr {
                    if byte == b'\'' || byte == b'"' {
                        if fstring_prefixed(bytes, index) {
                            // A nested f-string's replacement fields are
                            // executable code; scan it instead of masking it
                            // as a constant.
                            let nested_triple = bytes[index..].starts_with(&[byte, byte, byte]);
                            let width = if nested_triple { 3 } else { 1 };
                            fstring_stack.push((quote, triple, expr_depth));
                            masked.extend(std::iter::repeat_n(b' ', width));
                            uncommented.extend_from_slice(&bytes[index..index + width]);
                            index += width;
                            state = MaskState::Fstring {
                                quote: byte,
                                triple: nested_triple,
                                in_expr: false,
                                expr_depth: 0,
                            };
                            continue;
                        }
                        // A quoted string inside the expression is a
                        // constant, not code; mask it whole and ignore any
                        // braces it contains. Newlines stay in place so
                        // line numbers do not shift.
                        let mut close = index + 1;
                        while close < bytes.len() {
                            if bytes[close] == b'\\' && close + 1 < bytes.len() {
                                close += 2;
                                continue;
                            }
                            if bytes[close] == byte {
                                break;
                            }
                            close += 1;
                        }
                        let end = if close < bytes.len() {
                            close + 1
                        } else {
                            bytes.len()
                        };
                        let mut masked_index = index;
                        while masked_index < end {
                            if bytes[masked_index] == b'\\'
                                && masked_index + 1 < end
                                && bytes[masked_index + 1] == b'\n'
                            {
                                masked.push(b' ');
                                masked.push(b'\n');
                                masked_index += 2;
                            } else if bytes[masked_index] == b'\n' {
                                masked.push(b'\n');
                                masked_index += 1;
                            } else {
                                masked.push(b' ');
                                masked_index += 1;
                            }
                        }
                        uncommented.extend_from_slice(&bytes[index..end]);
                        index = end;
                        continue;
                    }
                    // Replacement-field expressions are executable code and
                    // stay visible. Literal format-specification text is not
                    // code and gets masked; replacement fields inside a
                    // specification are code again. Braces inside an
                    // expression belong to dict or set literals, so they
                    // count as brackets and never open a field.
                    if field_frames.last().is_some_and(|frame| frame.0) {
                        if byte == b'{' {
                            expr_depth += 1;
                            field_frames.push((false, 0));
                        } else if byte == b'}' {
                            expr_depth -= 1;
                            field_frames.pop();
                            if expr_depth == 0 {
                                in_expr = false;
                            }
                        } else {
                            masked.push(if byte == b'\n' { byte } else { b' ' });
                            uncommented.push(byte);
                            index += 1;
                            continue;
                        }
                    } else if byte == b'{' || byte == b'(' || byte == b'[' {
                        if let Some(frame) = field_frames.last_mut() {
                            frame.1 += 1;
                        }
                    } else if byte == b'}' || byte == b')' || byte == b']' {
                        let closes_bracket = field_frames.last().is_some_and(|frame| frame.1 > 0);
                        if closes_bracket {
                            if let Some(frame) = field_frames.last_mut() {
                                frame.1 -= 1;
                            }
                        } else {
                            expr_depth -= 1;
                            field_frames.pop();
                            if expr_depth == 0 {
                                in_expr = false;
                            }
                        }
                    } else if byte == b':' && field_frames.last().is_some_and(|frame| frame.1 == 0)
                    {
                        // A colon outside brackets starts the format
                        // specification of the innermost field.
                        if let Some(frame) = field_frames.last_mut() {
                            frame.0 = true;
                        }
                        masked.push(b' ');
                        uncommented.push(byte);
                        index += 1;
                        continue;
                    }
                    state = MaskState::Fstring {
                        quote,
                        triple,
                        in_expr,
                        expr_depth,
                    };
                    masked.push(byte);
                    uncommented.push(byte);
                    index += 1;
                } else if byte == b'\\' && index + 1 < bytes.len() {
                    masked.push(b' ');
                    masked.push(if bytes[index + 1] == b'\n' {
                        b'\n'
                    } else {
                        b' '
                    });
                    uncommented.push(byte);
                    uncommented.push(bytes[index + 1]);
                    index += 2;
                } else if triple && bytes[index..].starts_with(&[quote, quote, quote]) {
                    masked.extend_from_slice(b"   ");
                    uncommented.extend_from_slice(b"   ");
                    index += 3;
                    state = pop_fstring(&mut fstring_stack);
                } else if !triple && byte == quote {
                    masked.push(b' ');
                    uncommented.push(byte);
                    index += 1;
                    state = pop_fstring(&mut fstring_stack);
                } else if byte == b'\n' && !triple {
                    masked.push(byte);
                    uncommented.push(byte);
                    index += 1;
                    state = pop_fstring(&mut fstring_stack);
                } else if byte == b'{' && index + 1 < bytes.len() && bytes[index + 1] == b'{' {
                    masked.extend_from_slice(b"  ");
                    uncommented.extend_from_slice(b"{{");
                    index += 2;
                } else if byte == b'{' {
                    in_expr = true;
                    expr_depth = 1;
                    field_frames.push((false, 0));
                    state = MaskState::Fstring {
                        quote,
                        triple,
                        in_expr,
                        expr_depth,
                    };
                    masked.push(byte);
                    uncommented.push(byte);
                    index += 1;
                } else {
                    masked.push(if byte == b'\n' { byte } else { b' ' });
                    uncommented.push(byte);
                    index += 1;
                }
            }
            MaskState::Backticked {
                in_expr,
                expr_depth,
                expr_quote,
            } => {
                if in_expr {
                    if expr_quote != 0 {
                        // Quoted string inside the interpolation: literal
                        // text, masked so it is never scanned as code. An
                        // escaped newline keeps the line break so later
                        // findings report the correct physical line.
                        if byte == b'\\' && index + 1 < bytes.len() {
                            masked.push(b' ');
                            masked.push(if bytes[index + 1] == b'\n' {
                                b'\n'
                            } else {
                                b' '
                            });
                            uncommented.push(byte);
                            uncommented.push(bytes[index + 1]);
                            index += 2;
                        } else {
                            let quote = expr_quote;
                            let closing = byte == quote;
                            let blank = if byte == b'\n' { byte } else { b' ' };
                            masked.push(blank);
                            uncommented.push(byte);
                            index += 1;
                            state = MaskState::Backticked {
                                in_expr: true,
                                expr_depth,
                                expr_quote: if closing { 0 } else { quote },
                            };
                        }
                    } else if byte == b'"' || byte == b'\'' {
                        masked.push(b' ');
                        uncommented.push(byte);
                        index += 1;
                        state = MaskState::Backticked {
                            in_expr: true,
                            expr_depth,
                            expr_quote: byte,
                        };
                    } else if byte == b'/' && index + 1 < bytes.len() && bytes[index + 1] == b'*' {
                        // Block comment inside the interpolation: masked
                        // like comments elsewhere, never scanned as code.
                        masked.extend_from_slice(b"  ");
                        uncommented.extend_from_slice(b"  ");
                        index += 2;
                        while index < bytes.len()
                            && !(bytes[index] == b'*'
                                && index + 1 < bytes.len()
                                && bytes[index + 1] == b'/')
                        {
                            let blank = if bytes[index] == b'\n' { b'\n' } else { b' ' };
                            masked.push(blank);
                            uncommented.push(blank);
                            index += 1;
                        }
                        if index < bytes.len() {
                            masked.extend_from_slice(b"  ");
                            uncommented.extend_from_slice(b"  ");
                            index += 2;
                        }
                    } else if byte == b'}' && expr_depth == 0 {
                        masked.push(byte);
                        uncommented.push(byte);
                        index += 1;
                        state = MaskState::Backticked {
                            in_expr: false,
                            expr_depth: 0,
                            expr_quote: 0,
                        };
                    } else {
                        // Interpolation expression: executable code, kept
                        // visible; braces nest so inner blocks do not end
                        // the substitution.
                        let mut depth = expr_depth;
                        if byte == b'{' {
                            depth += 1;
                        } else if byte == b'}' {
                            depth -= 1;
                        }
                        masked.push(byte);
                        uncommented.push(byte);
                        index += 1;
                        state = MaskState::Backticked {
                            in_expr: true,
                            expr_depth: depth,
                            expr_quote: 0,
                        };
                    }
                } else if !go
                    && byte == b'\\'
                    && index + 1 < bytes.len()
                    && matches!(bytes[index + 1], b'`' | b'$' | b'\\')
                {
                    // Escaped backtick or dollar sign: literal text in a
                    // JavaScript template, not a delimiter. Go raw strings
                    // have no escapes, so there the backtick always ends the
                    // span.
                    masked.push(b' ');
                    masked.push(b' ');
                    uncommented.push(byte);
                    uncommented.push(bytes[index + 1]);
                    index += 2;
                } else if !go && byte == b'$' && index + 1 < bytes.len() && bytes[index + 1] == b'{'
                {
                    masked.extend_from_slice(b"${");
                    uncommented.extend_from_slice(b"${");
                    index += 2;
                    state = MaskState::Backticked {
                        in_expr: true,
                        expr_depth: 0,
                        expr_quote: 0,
                    };
                } else if byte == b'`' {
                    masked.push(b' ');
                    uncommented.push(byte);
                    index += 1;
                    state = MaskState::Normal;
                } else {
                    masked.push(if byte == b'\n' { byte } else { b' ' });
                    uncommented.push(byte);
                    index += 1;
                }
            }
        }
    }
    (
        String::from_utf8_lossy(&masked).into_owned(),
        String::from_utf8_lossy(&uncommented).into_owned(),
    )
}

fn char_literal_len(bytes: &[u8]) -> Option<usize> {
    if bytes.len() >= 3 && bytes[1] != b'\\' && bytes[2] == b'\'' {
        return Some(3);
    }
    if bytes.len() >= 4 && bytes[1] == b'\\' && bytes[3] == b'\'' {
        return Some(4);
    }
    None
}

// True when the identifier immediately before the string's opening quote is
// an f-string prefix (f, F, rf, fr, ...), which makes replacement fields
// executable. A word ending in f such as "if" is not a prefix.
fn fstring_prefixed(bytes: &[u8], quote_index: usize) -> bool {
    let mut index = quote_index;
    let mut prefix = String::new();
    while index > 0 {
        let byte = bytes[index - 1];
        if byte.is_ascii_alphanumeric() || byte == b'_' {
            prefix.push(byte as char);
            index -= 1;
        } else {
            break;
        }
    }
    let prefix = prefix.to_ascii_lowercase();
    !prefix.is_empty() && prefix.contains('f') && prefix.chars().all(|c| c == 'r' || c == 'f')
}

// Returns to the enclosing f-string's replacement expression when the
// closed f-string was nested inside one, otherwise back to normal code.
fn pop_fstring(stack: &mut Vec<(u8, bool, usize)>) -> MaskState {
    match stack.pop() {
        Some((quote, triple, expr_depth)) => MaskState::Fstring {
            quote,
            triple,
            in_expr: true,
            expr_depth,
        },
        None => MaskState::Normal,
    }
}

// Groups physical lines into logical statements: a line ending inside an
// open parenthesis or bracket is joined with the following lines so calls
// and signatures split across line breaks are analyzed whole. Findings use
// the first line of the statement.
fn logical_statements(masked: &str) -> Vec<(usize, usize, usize, usize, usize)> {
    let bytes = masked.as_bytes();
    let mut statements = Vec::new();
    let mut start = 0usize;
    let mut start_line = 1usize;
    let mut statement_line_start = 0usize;
    let mut statement_indent = 0usize;
    let mut line_start = 0usize;
    let mut line_indent = 0usize;
    let mut line = 1usize;
    let mut depth = 0i64;
    for (offset, &byte) in bytes.iter().enumerate() {
        match byte {
            b'\n' => {
                if depth <= 0 {
                    statements.push((
                        start_line,
                        start,
                        offset + 1,
                        statement_line_start,
                        statement_indent,
                    ));
                    start = offset + 1;
                    start_line = line + 1;
                    statement_line_start = offset + 1;
                    statement_indent = 0;
                    depth = 0;
                }
                line += 1;
                line_start = offset + 1;
                line_indent = bytes[line_start..]
                    .iter()
                    .take_while(|byte| **byte == b' ' || **byte == b'\t')
                    .count();
                if depth <= 0 {
                    statement_indent = line_indent;
                }
            }
            b';' if depth <= 0 => {
                statements.push((
                    start_line,
                    start,
                    offset + 1,
                    statement_line_start,
                    statement_indent,
                ));
                start = offset + 1;
                start_line = line;
                statement_line_start = line_start;
                statement_indent = line_indent;
            }
            b'(' | b'[' => depth += 1,
            b')' | b']' => depth -= 1,
            _ => {}
        }
    }
    if start < bytes.len() {
        statements.push((
            start_line,
            start,
            bytes.len(),
            statement_line_start,
            statement_indent,
        ));
    }
    statements
}

async fn request_id_middleware(
    State(state): State<AppState>,
    mut request: Request<axum::body::Body>,
    next: middleware::Next,
) -> Response {
    let request_id = request
        .headers()
        .get("x-request-id")
        .and_then(|value| value.to_str().ok())
        .filter(|value| !value.is_empty())
        .map(ToOwned::to_owned)
        .unwrap_or_else(|| {
            let sequence = state
                .request_sequence
                .fetch_add(1, std::sync::atomic::Ordering::Relaxed);
            format!("veriforge-{sequence}")
        });
    if let Ok(value) = HeaderValue::from_str(&request_id) {
        request.headers_mut().insert("x-request-id", value);
    }
    let mut response = next.run(request).await;
    if let Ok(value) = HeaderValue::from_str(&request_id) {
        response.headers_mut().insert("x-request-id", value);
    }
    response
}

fn check_rate_limit(limiter: &Mutex<RateLimitState>) -> Result<(), ApiError> {
    let mut limiter = limiter.lock().expect("rate limit lock poisoned");
    advance_bucket(&mut limiter);
    limiter.requests += 1;
    if limiter.requests > RATE_LIMIT_REQUESTS {
        return Err(ApiError::RateLimited);
    }
    Ok(())
}

fn check_validation_rate_limits(
    aggregate_limiter: &Mutex<RateLimitState>,
    keyed_limiter: &Mutex<RateLimitBuckets>,
    key: u64,
) -> Result<(), ApiError> {
    let mut aggregate = aggregate_limiter.lock().expect("rate limit lock poisoned");
    let mut buckets = keyed_limiter.lock().expect("rate limit lock poisoned");
    advance_bucket(&mut aggregate);
    let now = Instant::now();
    buckets.retain(|_, bucket| now.duration_since(bucket.window_started) < RATE_LIMIT_WINDOW);
    if !buckets.contains_key(&key) && buckets.len() >= MAX_RATE_LIMIT_BUCKETS {
        if let Some((oldest_key, _)) = buckets
            .iter()
            .min_by_key(|(_, bucket)| bucket.window_started)
        {
            let oldest_key = *oldest_key;
            buckets.remove(&oldest_key);
        }
    }
    let bucket = buckets.entry(key).or_insert(RateLimitState {
        window_started: now,
        requests: 0,
    });
    advance_bucket(bucket);
    if aggregate.requests >= RATE_LIMIT_REQUESTS || bucket.requests >= RATE_LIMIT_REQUESTS {
        return Err(ApiError::RateLimited);
    }
    aggregate.requests += 1;
    bucket.requests += 1;
    Ok(())
}

fn check_keyed_rate_limit(limiter: &Mutex<RateLimitBuckets>, key: u64) -> Result<(), ApiError> {
    let mut buckets = limiter.lock().expect("rate limit lock poisoned");
    let now = Instant::now();
    buckets.retain(|_, bucket| now.duration_since(bucket.window_started) < RATE_LIMIT_WINDOW);
    if !buckets.contains_key(&key) && buckets.len() >= MAX_RATE_LIMIT_BUCKETS {
        if let Some((oldest_key, _)) = buckets.iter().min_by_key(|(_, b)| b.window_started) {
            let oldest_key = *oldest_key;
            buckets.remove(&oldest_key);
        }
    }
    let bucket = buckets.entry(key).or_insert(RateLimitState {
        window_started: now,
        requests: 0,
    });
    advance_bucket(bucket);
    bucket.requests += 1;
    if bucket.requests > RATE_LIMIT_REQUESTS {
        return Err(ApiError::RateLimited);
    }
    Ok(())
}

fn advance_bucket(bucket: &mut RateLimitState) {
    if bucket.window_started.elapsed() >= RATE_LIMIT_WINDOW {
        bucket.window_started = Instant::now();
        bucket.requests = 0;
    }
}

#[cfg(test)]
fn authorization_hash(headers: &HeaderMap) -> u64 {
    bearer_token(headers)
        .as_deref()
        .map(authorization_hash_from_token)
        .unwrap_or_else(|| authorization_hash_from_token(""))
}

fn authorization_hash_from_token(token: &str) -> u64 {
    let mut hasher = std::collections::hash_map::DefaultHasher::new();
    token.hash(&mut hasher);
    hasher.finish()
}

fn app(state: AppState) -> Router {
    Router::new()
        .route("/healthz", get(health))
        .route("/v1/validate", post(validate))
        .route("/v1/scan", post(scan))
        .route("/v1/admin/token/rotate", post(rotate))
        .route("/v1/admin/token/revoke", post(revoke))
        .route("/v1/admin/token/reload", post(reload))
        .layer(DefaultBodyLimit::max(MAX_REQUEST_BODY_BYTES))
        .layer(RequestBodyLimitLayer::new(MAX_REQUEST_BODY_BYTES))
        .layer(TimeoutLayer::with_status_code(
            StatusCode::REQUEST_TIMEOUT,
            REQUEST_TIMEOUT,
        ))
        .layer(middleware::map_response(normalize_limit_response))
        .layer(middleware::from_fn_with_state(
            state.clone(),
            request_id_middleware,
        ))
        .with_state(state)
}

async fn normalize_limit_response(response: Response) -> Response {
    if response.status() == StatusCode::PAYLOAD_TOO_LARGE {
        return ApiError::PayloadTooLarge.into_response();
    }
    response
}

fn configured_state() -> Result<AppState, &'static str> {
    let token =
        env::var(AUTH_ENV).map_err(|_| "required authentication configuration is missing")?;
    let token = validate_token(&token)?;
    let admin_token = match env::var(ADMIN_AUTH_ENV) {
        Ok(value) if value.is_empty() => None,
        Ok(value) => Some(validate_token(&value)?),
        Err(env::VarError::NotPresent) => None,
        Err(_) => return Err("admin authentication configuration is invalid"),
    };
    Ok(new_state_with_admin(token, admin_token))
}

fn validate_token(token: &str) -> Result<String, &'static str> {
    if token.is_empty()
        || token.len() > 512
        || token.bytes().any(|byte| !(0x21..=0x7e).contains(&byte))
    {
        return Err("authentication configuration must be visible ASCII without whitespace");
    }
    Ok(token.to_owned())
}

#[cfg(test)]
fn new_state(token: String) -> AppState {
    new_state_with_admin(token, Some("test-admin-token".to_owned()))
}

fn new_state_with_admin(token: String, admin_token: Option<String>) -> AppState {
    AppState {
        token: Arc::new(RwLock::new(Arc::from(token))),
        admin_token: Arc::new(RwLock::new(admin_token.map(Arc::from))),
        validation_rate_limit: Arc::new(Mutex::new(HashMap::new())),
        validation_aggregate_rate_limit: Arc::new(Mutex::new(RateLimitState {
            window_started: Instant::now(),
            requests: 0,
        })),
        admin_rate_limit: Arc::new(Mutex::new(HashMap::new())),
        auth_failure_rate_limit: Arc::new(Mutex::new(RateLimitState {
            window_started: Instant::now(),
            requests: 0,
        })),
        public_rate_limit: Arc::new(Mutex::new(RateLimitState {
            window_started: Instant::now(),
            requests: 0,
        })),
        scan_slots: Arc::new(tokio::sync::Semaphore::new(MAX_CONCURRENT_SCANS)),
        audit: Arc::new(Mutex::new(Vec::new())),
        request_sequence: Arc::new(std::sync::atomic::AtomicU64::new(1)),
    }
}

#[tokio::main]
async fn main() {
    let state = configured_state().unwrap_or_else(|error| {
        eprintln!("security gateway configuration error: {error}");
        std::process::exit(1);
    });
    let port = match env::var("VERIFORGE_SECURITY_PORT") {
        Ok(value) => value.parse::<u16>().ok().filter(|port| *port != 0).unwrap_or_else(|| {
            eprintln!("security gateway configuration error: VERIFORGE_SECURITY_PORT must be an integer between 1 and 65535");
            std::process::exit(1);
        }),
        Err(env::VarError::NotPresent) => 8091,
        Err(env::VarError::NotUnicode(_)) => {
            eprintln!("security gateway configuration error: VERIFORGE_SECURITY_PORT must be valid text");
            std::process::exit(1);
        }
    };
    let host = env::var("VERIFORGE_SECURITY_HOST").unwrap_or_else(|_| "127.0.0.1".to_owned());
    let host = host
        .strip_prefix('[')
        .and_then(|host| host.strip_suffix(']'))
        .unwrap_or(&host);
    let address = host
        .parse::<std::net::IpAddr>()
        .map(|ip| SocketAddr::new(ip, port))
        .unwrap_or_else(|_| {
        eprintln!("security gateway configuration error: VERIFORGE_SECURITY_HOST must be a valid IPv4 or IPv6 address");
        std::process::exit(1);
    });
    let listener = tokio::net::TcpListener::bind(address)
        .await
        .unwrap_or_else(|error| {
            eprintln!("security gateway failed to bind: {error}");
            std::process::exit(1);
        });
    println!("veriforge security gateway listening on {address}");
    if let Err(error) = axum::serve(listener, app(state)).await {
        eprintln!("security gateway stopped: {error}");
        std::process::exit(1);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::body::Body;
    use http_body_util::BodyExt;
    use tower::ServiceExt;

    fn test_state() -> AppState {
        new_state("test-token".to_owned())
    }

    fn request(path: &str, token: Option<&str>) -> axum::http::Request<Body> {
        let mut builder =
            axum::http::Request::post(path).header(header::CONTENT_TYPE, "application/json");
        if let Some(token) = token {
            builder = builder.header(header::AUTHORIZATION, format!("Bearer {token}"));
        }
        builder.body(Body::empty()).unwrap()
    }

    #[test]
    fn command_policy_is_exact_and_fail_closed() {
        assert_eq!(validate_command("git diff --check"), None);
        assert!(validate_command("git diff --check; echo blocked").is_some());
        assert!(validate_command("curl https://example.com").is_some());
        assert!(validate_command("cargo test --locked\nblocked").is_some());
        assert!(validate_command(&"a".repeat(MAX_COMMAND_BYTES + 1)).is_some());
    }

    #[test]
    fn scan_flags_unsanitized_cli_output_write() {
        let source = "package main\n\nimport (\n\t\"flag\"\n\t\"os\"\n)\n\nfunc main() {\n\toutput := flag.String(\"output\", \"out.txt\", \"output file\")\n\tdata := []byte(\"sorted\")\n\tif err := os.WriteFile(*output, data, 0o644); err != nil {\n\t\tpanic(err)\n\t}\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 11);
        assert!(findings[0].message.contains("path traversal"));
        assert!(findings[0].message.contains("command-line argument"));
        assert!(findings[0].message.contains("output"));
    }

    #[test]
    fn scan_flags_python_argparse_output_write() {
        let source = "import argparse\n\nparser = argparse.ArgumentParser()\nparser.add_argument(\"--output\", required=True)\nargs = parser.parse_args()\n\nwith open(args.output, \"w\") as f:\n    f.write(html)\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 7);
        assert!(findings[0].message.contains("command-line argument"));
        assert!(findings[0].message.contains("output"));

        // F-string prefixes are Python evidence even when the replacement
        // field is the only executable code in the probe output.
        for quote in ["\"\"\"", "'''"] {
            let source = format!("f{quote}\n{{open(sys.argv[1], 'w')}}\n{quote}\n");
            let findings = scan_path_traversal(&source);
            assert_eq!(findings.len(), 1, "{findings:?}");
            assert_eq!(findings[0].severity, "high");
            assert_eq!(findings[0].line, 2);
        }

        // Either Python raw-f-string prefix order stays under Python string
        // rules rather than Rust raw-string masking.
        for prefix in ["fr", "rf"] {
            let source = format!("import sys\n{prefix}\"{{open(sys.argv[1], 'w')}}\"\n");
            let findings = scan_path_traversal(&source);
            assert_eq!(findings.len(), 1, "{findings:?}");
            assert_eq!(findings[0].severity, "high");
            assert_eq!(findings[0].line, 2);
        }

        // After Python is selected, Rust raw-string rules cannot close a
        // Python raw string early at its escaped quote.
        let source = "import sys\npath = sys.argv[1]\ntext = r\"abc \\\"\"; open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);

        // Preliminary probes use Python string rules for ambiguous zero-hash
        // raw strings, so even a Python cue after the escaped quote can
        // select the final Python pass.
        let source = "text = r\"abc \\\"\"; import sys\npath = sys.argv[1]\nopen(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);

        // Python slice steps are not Rust path evidence, so they cannot
        // disable f-string replacement-field scanning.
        let source = "import sys\nvalues = [1, 2, 3][::2]\nf\"{open(sys.argv[1], 'w')}\"\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);

        let source = "import sys\nstart = 0\nvalues = [1, 2, 3][start :: 2]\nf\"{open(sys.argv[1], 'w')}\"\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
    }

    #[test]
    fn scan_flags_typescript_cli_output_createwritestream() {
        let source = "const opts = parseArgs(argv);\nconst out = opts.output === \"-\" ? process.stdout : fs.createWriteStream(opts.output);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
        assert!(findings[0].message.contains("path traversal"));
        assert!(findings[0].message.contains("command-line argument"));
        assert!(findings[0].message.contains("output"));

        let source = "const opts = parseArgs(argv);\nconst data = fs.readFileSync(opts.file);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("command-line argument"));
        assert!(findings[0].message.contains("file"));
    }

    #[test]
    fn scan_allows_typescript_output_confined_to_root() {
        let source = "const resolved = path.resolve(opts.output);\nif (!resolved.startsWith(STORE_ROOT)) {\n  throw new Error(\"path escapes the store\");\n}\nfs.createWriteStream(resolved);\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn scan_sanitized_nested_read_does_not_clear_unsafe_write() {
        // The sanitizer in the nested read's operand clears that read only;
        // the unsanitized destination of the outer write is still reported.
        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(opts.output, fs.readFileSync(allowed_path));\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
        assert!(findings[0].message.contains("command-line argument"));
        assert!(findings[0].message.contains("output"));
    }

    #[test]
    fn scan_template_escapes_and_quoted_braces() {
        // An escaped backtick stays literal text instead of ending the
        // template and swallowing the code that follows it.
        let source = "const help = `usage \\`--output\\` path`;\nconst out = fs.createWriteStream(opts.output);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
        assert!(findings[0].message.contains("output"));

        // An escaped ${ is literal text, not an interpolation.
        let source = "const banner = `copy \\${opts.output} here`;\nconst out = fs.createWriteStream(opts.output);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].line, 2);

        // A quoted brace inside an interpolation does not end the
        // substitution, so the path value behind it stays visible.
        let source = "const opts = parseArgs(argv);\nconst out = fs.createWriteStream(`${\"}\" + opts.output}`);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
        assert!(findings[0].message.contains("output"));

        // Quoted text inside an interpolation is literal, never scanned as
        // a sink call.
        let source = "const note = `${label(\"fs.createWriteStream(opts.output)\")}`;\nfs.writeFileSync(\"fixed.txt\", data);\n";
        assert!(scan_path_traversal(source).is_empty());

        // A block comment inside an interpolation is not scanned as code.
        let source = "const opts = parseArgs(argv);\nconst out = fs.createWriteStream(`${data /* fs.createWriteStream(opts.output) */}`);\n";
        assert!(scan_path_traversal(source).is_empty());

        // Go raw strings are never templates: ${...} stays masked literal
        // text even when it spells a sink call.
        let source = "package main\n\nvar docs = `${os.Create(os.Getenv(\"P\"))}`\n";
        assert!(scan_path_traversal(source).is_empty());

        // A JavaScript identifier named `func` must not select Go rules and
        // mask the template.
        let source = "const func = () => 1;\nfs.writeFileSync(`${opts.output}`, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));

        // An escaped newline inside a quoted interpolation string keeps the
        // line break, so a later finding reports the correct physical line.
        let source = "const s = `${\"a\\\nb\"}`;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].line, 3);

        // A comparison in the sink's arguments does not strand the angle
        // depth and hide the path operand.
        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(n < 2 ? \"fixed\" : opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));
    }

    #[test]
    fn unrelated_template_sanitizer_does_not_hide_tracked_component() {
        // sanitize(other) only covers that interpolation. The separately
        // tracked path component remains an unsanitized write destination.
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nfs.writeFileSync(`${sanitize(other)}/${path}`, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));

        // When the tracked component itself is transformed and the remaining
        // component is fixed, no controlled path reaches the write.
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nfs.writeFileSync(`${sanitize(path)}/${other}`, data);\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn sanitizer_spans_include_parenthesized_callees_and_method_receivers() {
        let source =
            "const opts = parseArgs(argv);\nfs.writeFileSync((sanitize)(opts.output), data);\n";
        assert!(scan_path_traversal(source).is_empty());

        let source = "fn save(path: &str) {\n    fs::write(std::path::Path::new(path).canonicalize().unwrap(), b\"data\");\n}\n";
        assert!(scan_path_traversal(source).is_empty());

        // A conditional branch before the method receiver is not part of that
        // receiver even though Rust scope separators use doubled colons.
        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(useRaw?opts.output:getPath().sanitize(), data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));

        // Callee chains are classified once, while nested call arguments are
        // still scanned for transform calls.
        let long_callee = "a".repeat(12_000);
        let operand = format!("{long_callee}(sanitize(path))");
        let spans = transform_call_spans(&operand);
        assert_eq!(spans.len(), 1);
        assert_eq!(&operand[spans[0].0..spans[0].1], "sanitize(path)");

        // Matching parentheses are reused instead of rescanning every nested
        // group, while sanitizers inside those groups remain visible.
        let nested = format!("{}opts.output{}", "(".repeat(6_000), ")".repeat(6_000));
        assert!(transform_call_spans(&nested).is_empty());
        let nested = format!("{}sanitize(path){}", "(".repeat(100), ")".repeat(100));
        assert_eq!(transform_call_spans(&nested).len(), 1);
    }

    #[test]
    fn scan_sanitized_sink_copy_does_not_clear_original_path() {
        // sanitize(path) produces a safe copy for that read only; it does not
        // mutate the original tracked value used by the later write.
        let source =
            "import os\npath = os.Getenv(\"P\")\nos.ReadFile(sanitize(path))\nopen(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
    }

    #[test]
    fn scan_reports_writes_around_same_path_operand_sanitizer() {
        // The write and the sanitizing read use the same tracked path. Both
        // writes remain unsanitized because the read only sanitizes a copy.
        let source = "func save(path string) {\n\tos.WriteFile(path, []byte(\"x\"), 0644); os.ReadFile(sanitize(path))\n\tos.Create(path)\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 2);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
        assert_eq!(findings[1].severity, "high");
        assert_eq!(findings[1].line, 3);
        assert!(findings
            .iter()
            .all(|finding| finding.message.contains("path")));
    }

    #[test]
    fn assignment_sanitizer_does_not_cover_sibling_sink_operand() {
        // sanitize(other) clears only that read's operand in the assignment;
        // the sibling read of opts.file remains unsanitized.
        let source = "const opts = parseArgs(argv);\nconst data = [\n  fs.readFileSync(sanitize(other)),\n  fs.readFileSync(opts.file)\n];\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 4);
        assert!(findings[0].message.contains("file"));

        // A sanitized copy assignment does not mutate the original source,
        // while a self-assigned transform does sanitize that source value.
        let source =
            "import os\npath = os.Getenv(\"P\")\nclean = sanitize(path)\nopen(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);

        let source =
            "import os\npath = os.Getenv(\"P\")\npath = sanitize(path)\nopen(path, \"w\")\n";
        assert!(scan_path_traversal(source).is_empty());

        // A transform wrapping the complete assignment result still applies
        // even when a sink nested inside it has its own sanitized operand.
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nconst clean = sanitize(fs.readFileSync(sanitize(path), \"utf8\"));\nfs.writeFileSync(clean, data);\n";
        assert!(scan_path_traversal(source).is_empty());

        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nconst clean = fs.readFileSync(sanitize(path), \"utf8\");\nfs.writeFileSync(clean, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("clean"));

        // A sanitizer in a discarded comma-expression operand does not
        // transform the path value actually returned by that expression.
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nconst result = (sanitize(other), fs.readFileSync(sanitize(path)), path);\nfs.writeFileSync(result, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("result"));

        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nconst clean = await (sanitize(path));\nfs.writeFileSync(clean, data);\n";
        assert!(scan_path_traversal(source).is_empty());

        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nconst clean = fs.realpathSync(path);\nfs.writeFileSync(clean, data);\n";
        assert!(scan_path_traversal(source).is_empty());

        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nconst clean = await fs.promises . realpath(path);\nfs.writeFileSync(clean, data);\n";
        assert!(scan_path_traversal(source).is_empty());

        assert!(assignment_result_transformed("sanitize(path);"));
        assert!(assignment_result_transformed("(sanitize(path));"));
        assert!(assignment_result_transformed("await (sanitize(path));"));
        assert!(assignment_result_transformed(
            "fs::canonicalize(filename)?;"
        ));
        assert!(assignment_result_transformed(
            "(fs::canonicalize(filename)?);"
        ));
        assert!(assignment_result_transformed("fs.realpathSync(path);"));
        assert!(assignment_result_transformed(
            "::std::fs::canonicalize(path)?;"
        ));
        assert!(assignment_result_transformed(
            "std::fs::canonicalize::<&str>(path)?;"
        ));
        assert!(assignment_result_transformed(
            "Path::new(path).canonicalize()?;"
        ));
        assert!(assignment_result_transformed(
            "std::path::Path::new(path).canonicalize().unwrap();"
        ));
        assert!(assignment_result_transformed(
            "std::path::Path::new(path).canonicalize().expect(msg);"
        ));
        assert!(assignment_result_transformed(
            " &std::path::Path::new(path).canonicalize()?;"
        ));
        assert!(assignment_result_transformed(
            " & std::path::Path::new(path).canonicalize()?;"
        ));
        let repeated_extraction = format!("sanitize(path){};", ".unwrap()".repeat(1_600));
        assert!(assignment_result_transformed(&repeated_extraction));
        let nested_groups = format!("{}sanitize(path){};", "(".repeat(6_000), ")".repeat(6_000));
        assert!(assignment_result_transformed(&nested_groups));
        assert!(!assignment_result_transformed(
            "(Path::new(path).canonicalize()?, path);"
        ));
        assert!(!assignment_result_transformed("path*copies().sanitize();"));

        let unary = "*copies().sanitize()";
        let method = unary.find("sanitize").unwrap();
        assert_eq!(receiver_bounds(unary, method).0, 0);
        let binary = "path*copies().sanitize()";
        let method = binary.find("sanitize").unwrap();
        assert_ne!(receiver_bounds(binary, method).0, 0);
        assert!(!assignment_result_transformed("(sanitize(other), path);"));

        // A successful canonicalization extracted with the try operator is a
        // transformed assignment result even when its receiver is a constructor
        // call.
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nconst clean = Path::new(path).canonicalize()?;\nfs.writeFileSync(clean, data);\n";
        let findings = scan_path_traversal(source);
        assert!(
            !findings
                .iter()
                .any(|finding| finding.line == 4 && finding.severity == "high"),
            "{findings:?}"
        );

        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nconst result = (Path::new(path).canonicalize()?, path);\nfs.writeFileSync(result, data);\n";
        let findings = scan_path_traversal(source);
        let write_findings: Vec<_> = findings
            .iter()
            .filter(|finding| finding.line == 4 && finding.severity == "high")
            .collect();
        assert_eq!(write_findings.len(), 1, "{findings:?}");
        assert!(write_findings[0].message.contains("result"));

        // Result extraction preserves the canonicalized value for a later
        // write.
        let source = "fn save(path: &str) {\n    let clean = std::path::Path::new(path).canonicalize().unwrap();\n    std::fs::write(clean, b\"data\");\n}\n";
        let findings = scan_path_traversal(source);
        assert!(
            !findings
                .iter()
                .any(|finding| finding.line == 3 && finding.severity == "high"),
            "{findings:?}"
        );

        // A unary reference at the start of the right-hand side still covers
        // the complete transformed receiver after whitespace is skipped.
        let source = "fn save(path: &str) {\n    let clean = & std::path::Path::new(path).canonicalize()?;\n    std::fs::write(clean, b\"data\")?;\n}\n";
        let findings = scan_path_traversal(source);
        assert!(
            !findings
                .iter()
                .any(|finding| finding.line == 3 && finding.severity == "high"),
            "{findings:?}"
        );

        // Binary multiplication is not unary receiver syntax even without
        // whitespace around the operator.
        let source =
            "def save(path):\n    clean = path*copies().sanitize()\n    open(clean, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert!(
            findings
                .iter()
                .any(|finding| finding.line == 3 && finding.severity == "high"),
            "{findings:?}"
        );
    }

    #[test]
    fn angle_brackets_distinguish_generics_and_comparisons() {
        let text = "n<2 ? \"fixed\" : opts.output, data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "n<2 ? \"fixed\" : opts.output"
        );

        let text = "std::convert::identity::<String >(path), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "std::convert::identity::<String >(path)"
        );

        // A comparison inside a nested call cannot pair with a `>` in the
        // next top-level argument.
        let text = "String(n<limit), m>0 ? data : other";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(&text[bounds[0].0..bounds[0].1], "String(n<limit)");

        // Rust turbofish type arguments can contain references and multiple
        // type parameters without exposing their comma as an argument split.
        let text = "path_for::<&str, _>(path), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(&text[bounds[0].0..bounds[0].1], "path_for::<&str, _>(path)");

        // Explicit turbofish syntax may carry numeric const arguments.
        let text = "path_for::<3, _>(path), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(&text[bounds[0].0..bounds[0].1], "path_for::<3, _>(path)");

        // Nested generic delimiters stay inside the outer type list in both
        // TypeScript and Rust spellings.
        let text = "convert<Box<string>, number>(opts.output), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "convert<Box<string>, number>(opts.output)"
        );

        let text = "convert::<Box<str>, _>(path), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "convert::<Box<str>, _>(path)"
        );

        // Rust associated functions can continue through `::` after an
        // explicit turbofish list.
        let text = "Factory::<String, u8>::path_for(path), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "Factory::<String, u8>::path_for(path)"
        );

        // A conditional type may use `?` and `:` inside a TypeScript type
        // argument.
        let text = "convert<T extends U ? X : Y, number>(opts.output), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "convert<T extends U ? X : Y, number>(opts.output)"
        );

        // Optional properties in object types also use `?`.
        let text = "convert<{ output?: string }, number>(opts.output), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "convert<{ output?: string }, number>(opts.output)"
        );

        // Whitespace before the type list and negative numeric literal types
        // remain part of the conversion operand.
        let text = "convert <string, number>(opts.output), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "convert <string, number>(opts.output)"
        );

        let text = "convert<-1, number>(opts.output), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "convert<-1, number>(opts.output)"
        );

        let text = "convert<Box <string>, number>(opts.output), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "convert<Box <string>, number>(opts.output)"
        );

        // Comparisons inside Rust const-expression blocks do not open or
        // close generic type lists, including when both operators appear.
        let text = "path_for::<{ N < M }, _>(path), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "path_for::<{ N < M }, _>(path)"
        );

        let text = "path_for::<{ N > M }, _>(path), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "path_for::<{ N > M }, _>(path)"
        );

        let text = "path_for::<Inner<{4 > 3}, u8>>(path), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_eq!(bounds.len(), 2);
        assert_eq!(
            &text[bounds[0].0..bounds[0].1],
            "path_for::<Inner<{4 > 3}, u8>>(path)"
        );

        // Subtraction-like expressions still are not type arguments.
        let text = "convert<number - 1, string>(opts.output), data";
        let bounds = arg_bounds(text, 0, text.len(), true);
        assert_ne!(
            bounds.first().map(|&(start, end)| &text[start..end]),
            Some("convert<number - 1, string>(opts.output)")
        );
    }

    #[test]
    fn scan_preserves_path_inside_turbofish_reference_conversion() {
        let source = "fn save(path: &str, data: &[u8]) {\n    fs::write(path_for::<&str, _>(path), data);\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));

        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(convert<Box<string>, number>(opts.output), data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));

        let source = "fn save(path: &str, data: &[u8]) {\n    fs::write(Factory::<String, u8>::path_for(path), data);\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));

        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(convert<T extends U ? X : Y, number>(opts.output), data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));

        // A property named `extends` inside the checked type does not clear
        // the conditional type introduced by the leading `extends` keyword.
        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(convert<T extends typeof obj.extends ? X : Y, number>(opts.output), data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));

        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(convert <string, number>(opts.output), data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));

        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(convert<-1, number>(opts.output), data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));

        let source = "fn save(path: &str, data: &[u8]) {\n    fs::write(path_for::<Inner<{4 > 3}, u8>>(path), data);\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));
    }

    #[test]
    fn comparison_close_in_payload_does_not_join_write_arguments() {
        // The payload comparison's `>` is not a generic close for the path
        // comparison's `<`; both possible write paths remain literals.
        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(a<b ? \"x\" : \"y\", c>(opts.output.length) ? \"yes\" : \"no\");\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn scan_template_comments_nested_templates_and_regexes() {
        // A line comment inside an interpolation cannot close it early.
        let source = "const opts = parseArgs(argv);\nconst note = `${1 // }\n  + fs.readFileSync(opts.file)}`;\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("file"));

        // A brace inside a nested template's literal text does not close the
        // outer interpolation or hide the following write.
        let source = "const opts = parseArgs(argv);\nconst s = `${`}`}`;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);
        assert!(findings[0].message.contains("output"));

        // Quotes inside a regular-expression literal do not become string
        // delimiters, while division remains visible executable syntax.
        let source = "const opts = parseArgs(argv);\nconst note = `${/\"/.test(label)}`;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);

        let source = "const opts = parseArgs(argv);\nconst note = `${a / b / c}`;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);

        // The opener's `*` in `/*/` is not reused as the closer, so the
        // sink-like text remains inside the block comment and is hidden.
        let source = "const opts = parseArgs(argv);\nconst note = `${1 /*/ fs.readFileSync(opts.file) */}`;\n";
        assert!(scan_path_traversal(source).is_empty());

        // A postfix increment completes its operand before chained division.
        let source = "const note = `${counter++ / divisor / scale}`;\n";
        let (masked, _) = mask_source(source, false, false, false, true);
        assert!(masked.contains("counter++ / divisor / scale"));

        // A property named like a keyword is still a value, not a regex
        // prefix keyword.
        let source = "const opts = parseArgs(argv);\nconst note = `${obj.return / fs.readFileSync(opts.file) / scale}`;\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("file"));

        // An empty object literal inside an interpolation consumes each
        // closing brace once and does not hide the following write.
        let source = "const opts = parseArgs(argv);\nconst s = `${{}}`;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);
        assert!(findings[0].message.contains("output"));

        // Comments between a dot and a property name do not turn a keyword-like
        // property into a regex-prefix keyword.
        let source = "const opts = parseArgs(argv);\nconst note = `${obj./* note */return / fs.readFileSync(opts.file) / scale}`;\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("file"));

        // A regex can start the statement body after a control-flow header,
        // while a call close still leaves a following slash as division.
        let source = "const opts = parseArgs(argv);\nconst note = `${(() => { if (ok) /[{]/.test(s); })()}`;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);

        let source = "const note = `${foo() / divisor / scale}`;\n";
        let (masked, _) = mask_source(source, false, false, false, true);
        assert!(masked.contains("foo() / divisor / scale"));

        let source = "const opts = parseArgs(argv);\nconst note = `${(async () => { for await (const s of xs) /[{]/.test(s); })()}`;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);

        // A regex can also start the next statement after a block closes,
        // while an object expression close still leaves division visible.
        let source = "const opts = parseArgs(argv);\nconst note = `${(() => { if (ok) {} /[{]/.test(s); })()}`;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);

        let source = "const note = `${({ key: value }) / divisor / scale}`;\n";
        let (masked, _) = mask_source(source, false, false, false, true);
        assert!(masked.contains("}) / divisor / scale"));

        // Backslash-CRLF is one string line continuation, so the closing quote
        // is not mistaken for a new string opener.
        let source = "const opts = parseArgs(argv);\nconst note = `${\"abc\\\r\n\" + fs.readFileSync(opts.file)}`;\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("file"));

        // The same continuation rule applies to strings outside templates.
        let source = "const opts = parseArgs(argv);\nconst banner = \"abc\\\r\n\";\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
        assert!(findings[0].message.contains("output"));
    }

    #[test]
    fn normal_source_masks_javascript_regexes_and_single_strings() {
        // Regex contents are literal text, even when they look like a sink.
        let source = "const opts = parseArgs(argv);\nconst pattern = /fs.readFileSync(opts.file)/;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);
        assert!(findings[0].message.contains("output"));

        // A quote inside a regex does not hide the following write.
        let source = "const opts = parseArgs(argv);\nconst pattern = /\"/; fs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));

        // Division outside templates remains executable syntax.
        let source = "const opts = parseArgs(argv);\nconst value = numerator / denominator / scale;\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");

        // JavaScript single-quoted strings can contain multiple characters;
        // unlike a Rust lifetime they end at a closing quote on the line.
        let source = "const opts = parseArgs(argv);\nfs.writeFileSync('opts.output', data);\n";
        assert!(scan_path_traversal(source).is_empty());

        let rust = "fn demo<'a>(path: &'a str) {\n    fs::write(path, b\"data\");\n}\n";
        let (masked, _) = mask_source(rust, false, false, false, true);
        assert!(masked.contains("'a"), "{masked}");

        // Division after a keyword-like property or postfix update remains
        // visible, so the read between the slashes is still scanned.
        let source = "const opts = parseArgs(argv);\nconst value = obj.return / fs.readFileSync(opts.file) / scale;\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("file"));

        let source = "const opts = parseArgs(argv);\nconst value = counter++ / fs.readFileSync(opts.file) / scale;\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("file"));

        // Escaped newlines inside JavaScript strings stay physical newlines
        // in the masked source, preserving later line numbers.
        let source = "const opts = parseArgs(argv);\nconst banner = 'a\\\nb';\nfs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].line, 4);

        // Regex parsing consumes malformed overlong text as one literal rather
        // than retrying later slashes or exposing its quotes as string delimiters.
        let long = "a".repeat(1_024);
        let source = format!(
            "const opts = parseArgs(argv);\nconst note = `${{/{long}\"/}}`; fs.writeFileSync(opts.output, data);\n"
        );
        let findings = scan_path_traversal(&source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));
    }

    #[test]
    fn rust_lifetimes_and_labels_do_not_use_javascript_string_rules() {
        let source = "fn save<'a, 'b>(path: &'a str, other: &'b str) {\n    std::fs::write(path, b\"data\");\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));

        let source = "fn save<'a>(path: &'a str) {\n    'outer: loop { break 'outer; continue 'outer; std::fs::write(path, b\"data\"); }\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));

        // Rust raw strings end at their hash delimiter, so triple quotes in
        // their contents cannot mask the rest of the file.
        for prefix in ["r", "cr"] {
            let source = format!(
                r##"fn print(path: &str) {{
    let quote = {prefix}#"
"""
"#;
    std::fs::write(path, b"data");
}}
"##
            );
            let findings = scan_path_traversal(&source);
            assert_eq!(findings.len(), 1, "{findings:?}");
            assert_eq!(findings[0].severity, "high");
            assert!(findings[0].message.contains("path"));
        }

        // Async Rust declarations are strong Rust evidence before an
        // ambiguous zero-hash raw string, so later Python-looking strings do
        // not select Python escaping rules.
        let source = r#"async fn save(path: &str) {
    let a = r"x\"; let b = "print(1)"; std::fs::write(path, b"data");
}
"#;
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));

        assert!(has_rust_path_evidence("std :: fs :: write"));
        assert!(!has_rust_path_evidence("[::2]"));
        assert!(!has_rust_path_evidence("[ :: 2]"));
        assert!(!has_rust_path_evidence("[start :: 2]"));

        // `with` is an ordinary identifier in Rust, not evidence that
        // overrides visible Rust paths when selecting string rules.
        let source = r##"use std::fs;
let with = 1;
let path = std::env::var("PATH").unwrap();
let quote = r#"
"""
"#;
fs::write(path, b"data");
"##;
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));
    }

    #[test]
    fn javascript_language_probe_ignores_literals_and_recognizes_node_fragments() {
        // A Go-like token inside a JavaScript string cannot select Go masking.
        let source = "const opts = parseArgs(argv);\nconst label = ':=';\nfs.writeFileSync(`${opts.output}`, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);

        // An identifier named `impl` is not a Rust implementation block.
        let source = "const impl = 1;\nfs.writeFileSync('opts.output', data);\n";
        assert!(scan_path_traversal(source).is_empty());

        // Asynchronous and promise-based Node spellings are JavaScript evidence.
        let source = "fs.writeFile('opts.output', data, done);\n";
        assert!(scan_path_traversal(source).is_empty());
        let source = "fs.promises.writeFile('opts.output', data);\n";
        assert!(scan_path_traversal(source).is_empty());

        // Backslash-CRLF continues a top-level single-quoted string, so sink
        // text on the continuation line remains literal rather than code.
        let source = "const opts = parseArgs(argv);\nconst help = 'abc\\\r\nfs.writeFileSync(opts.output, data)';\n";
        assert!(scan_path_traversal(source).is_empty());

        // An aliased Go import is not a plain Python import merely because
        // the probe masks its module string.
        let source = "package main\nimport os \"os\"\nvar docs = `${os.Create(os.Getenv(\"P\"))}`\nfunc main() { _ = os.Args }\n";
        assert!(scan_path_traversal(source).is_empty());

        // Python-shaped text inside interpolation-looking text of a Go raw
        // string is still literal and cannot suppress the real operation.
        let source = "package main\nimport \"os\"\nvar docs = `${def check(path): if \"..\" in path: raise ValueError()}`\nfunc main() { os.Create(os.Getenv(\"P\")) }\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");

        // An escaped JavaScript template backtick does not expose literal
        // template text as Go evidence in the structural probe.
        let source = "const opts = parseArgs(argv);\nconst s = `abc\\` tail :=`;\nfs.writeFileSync(`${opts.output}`, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
    }

    #[test]
    fn normal_source_tracks_statement_and_assertion_context() {
        // A function declaration body is a block, so a following slash starts
        // a regex statement rather than division.
        let source = "const opts = parseArgs(argv);\nfunction f() {} /\"/; fs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("output"));

        // A postfix non-null assertion completes its operand; the following
        // slash is division and the read remains visible.
        let source = "const opts = parseArgs(argv);\nconst value = input! / fs.readFileSync(opts.file) / scale;\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("file"));

        // A function expression is a value; division after its closing body
        // remains executable syntax rather than a regex opener.
        let source = "const opts = parseArgs(argv);\nconst value = function() {} / fs.readFileSync(opts.file) / scale;\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("file"));

        // Comments and the async modifier do not turn a declaration into an
        // expression, while an assigned async function remains an expression.
        for source in [
            "const opts = parseArgs(argv);\n/* note */ function f() {} /\"/; fs.writeFileSync(opts.output, data);\n",
            "const opts = parseArgs(argv);\nasync function f() {} /\"/; fs.writeFileSync(opts.output, data);\n",
            "const opts = parseArgs(argv);\nconst label = \"x\"\nfunction f() {} /\"/; fs.writeFileSync(opts.output, data);\n",
            "const opts = parseArgs(argv);\nconst async = 1;\nconst value = async\nfunction f() {} /\"/; fs.writeFileSync(opts.output, data);\n",
        ] {
            let findings = scan_path_traversal(source);
            assert_eq!(findings.len(), 1, "{findings:?}");
            assert_eq!(findings[0].severity, "high");
            assert!(findings[0].message.contains("output"));
        }
        let source = "const opts = parseArgs(argv);\nconst f = async function() {}; fs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");

        // A semicolon-separated segment uses the physical line where the
        // segment starts.
        let source = "const x = (\n  1); fs.writeFileSync(process.argv[2], data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].line, 2);

        // JavaScript control statements do not use Python's inline-suite
        // conditional ownership after a semicolon.
        let source = "function save(path) {\n    if (ok) noop(); path = \"fixed\"\n    fs.writeFileSync(path, data);\n}\n";
        let findings = scan_path_traversal(source);
        assert!(findings.is_empty(), "{findings:?}");
    }

    #[test]
    fn return_payload_sanitizer_and_assignment_rhs_do_not_hide_file_calls() {
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nreturn fs.writeFileSync(path, sanitize(data));\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));

        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\npath = sanitize(fs.readFileSync(path, \"utf8\"));\n";
        let findings = scan_path_traversal(source);
        assert!(
            findings.iter().any(|finding| {
                finding.severity == "medium"
                    && finding.line == 3
                    && finding.message.contains("path")
            }),
            "{findings:?}"
        );

        // Semicolon-separated statements on one physical line are processed
        // in source order.
        let source = "const opts = parseArgs(argv); const path = opts.output; fs.writeFileSync(path, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));

        // Parameters in a one-line function body are registered before the
        // body sink is checked.
        let source = "function save(path) { fs.writeFileSync(path, data); }\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("path"));
    }

    #[test]
    fn javascript_dynamic_import_does_not_select_go_masking() {
        let source = "const opts = parseArgs(argv);\nconst s = `${\nimport (\"./m\")\n}`;\nfs.writeFileSync(`${opts.output}`, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 5);
        assert!(findings[0].message.contains("output"));
    }

    #[test]
    fn typescript_import_does_not_select_python_masking() {
        // TypeScript's `import ... from` spelling is not Python's
        // `from ... import ...` statement. Python rules would expose the
        // line comment and disable generic angle parsing for the write.
        let source = "import fs from \"node:fs\";\nconst opts = parseArgs(argv);\n// fs.writeFileSync(opts.output, data);\nfs.writeFileSync(convert<Box<string>, number>(opts.output), data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
        assert!(findings[0].message.contains("output"));

        assert!(looks_like_python(
            "from pathlib import(\n    Path,\n)\n",
            "from pathlib import(\n    Path,\n)\n"
        ));
        assert!(looks_like_python(
            "from pathlib import Path\n",
            "from pathlib import Path\n"
        ));
        assert!(!looks_like_python(
            "import fs from \"node:fs\";\n",
            "import fs from \"node:fs\";\n"
        ));

        // A JavaScript import split after `from` is still not a Python
        // import, so regex masking remains active.
        let source = "import fs from\n\"node:fs\";\nconst opts = parseArgs(argv);\nconst value = /\"/; fs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");

        // The complete import is classified across the line break before
        // `from`, while adjacent Python import forms remain valid evidence.
        let source = "import fs\nfrom \"node:fs\";\nconst opts = parseArgs(argv);\nconst value = /\"/; fs.writeFileSync(opts.output, data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert!(looks_like_python(
            "import sys\nfrom pathlib import Path\n",
            "import sys\nfrom pathlib import Path\n"
        ));
    }

    #[test]
    fn deeply_nested_templates_do_not_use_call_stack() {
        let mut nested = String::from("value");
        for _ in 0..2000 {
            nested = format!("`${{{}}}`", nested);
        }
        let source = format!("{}\nfs.writeFileSync(opts.output, data);\n", nested);
        let (masked, _) = mask_source(&source, false, false, false, true);
        assert_eq!(masked.len(), source.len());
        assert!(masked.contains("fs.writeFileSync"));
    }

    #[test]
    fn scan_checks_nested_and_template_ts_sinks() {
        // A fixed-path outer write must not hide the controlled nested read.
        let source = "const opts = parseArgs(argv);\nfs.writeFileSync(\"fixed.txt\", fs.readFileSync(path.join(ROOT, opts.file)));\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 2);
        assert!(findings[0].message.contains("command-line argument"));
        assert!(findings[0].message.contains("file"));

        // A template literal wrapping the path stays visible to the sink check.
        let source =
            "const opts = parseArgs(argv);\nconst out = fs.createWriteStream(`${opts.output}`);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
        assert!(findings[0].message.contains("command-line argument"));
        assert!(findings[0].message.contains("output"));

        // Literal template text and Go raw strings are still masked.
        let source = "func example() {\n\tdocs := `example:\n\tfs.createWriteStream(opts.output)\n\t`\n\tos.Create(\"fixed.txt\")\n}\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn scan_flags_unsanitized_environment_and_request_paths() {
        let source = "import os\npath = os.environ[\"EXPORT_PATH\"]\nos.makedirs(path)\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("environment variable"));
        assert!(findings[0].message.contains("path traversal"));

        let source = "func handler(w http.ResponseWriter, r *http.Request) {\n\tfile := r.URL.Query().Get(\"file\")\n\thttp.ServeFile(w, r, file)\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("request parameter"));
        assert!(findings[0].message.contains("file"));
    }

    #[test]
    fn scan_flags_unsanitized_function_parameter_read() {
        let source = "def render(path):\n    with open(path) as f:\n        return f.read()\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 2);
        assert!(findings[0].message.contains("function parameter"));
        assert!(findings[0].message.contains("path"));
    }

    #[test]
    fn scan_allows_canonicalized_prefix_checked_paths() {
        let source = "func writeFile(path string, data []byte) error {\n\tclean, err := filepath.EvalSymlinks(path)\n\tif err != nil {\n\t\treturn err\n\t}\n\tif !strings.HasPrefix(clean, allowedRoot) {\n\t\treturn errors.New(\"path escapes the store\")\n\t}\n\treturn os.WriteFile(clean, data, 0o644)\n}\n";
        assert!(scan_path_traversal(source).is_empty());

        let source = "fn save(filename: &str, data: &[u8]) -> std::io::Result<()> {\n    let canonical = fs::canonicalize(filename)?;\n    if !canonical.starts_with(STORE_ROOT) {\n        return Err(std::io::Error::new(std::io::ErrorKind::PermissionDenied, \"outside store\"));\n    }\n    fs::write(canonical, data)\n}\n";
        assert!(scan_path_traversal(source).is_empty());

        let source = "def save(path, data):\n    if not path.startswith(ROOT):\n        raise ValueError(\"outside root\")\n    with open(path, \"w\") as handle:\n        handle.write(data)\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn scan_allows_hardcoded_literal_paths() {
        let source = "func writeFixed(data []byte) error {\n\treturn os.WriteFile(\"result.txt\", data, 0o644)\n}\n";
        assert!(scan_path_traversal(source).is_empty());

        let source =
            "with open(\"data.csv\", newline=\"\") as f:\n    rows = list(csv.reader(f))\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn scan_ignores_comments_and_string_literals() {
        let source = "func example(path string) {\n\t// os.Create(path) in a comment must not be flagged.\n\tprintln(\"os.Create(path)\")\n\tos.Create(\"fixed.txt\")\n}\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn scan_assembles_calls_and_signatures_across_lines() {
        let source =
            "def render(path):\n    with open(\n        path, \"w\"\n    ) as handle:\n        handle.write(data)\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
        assert!(findings[0].message.contains("function parameter"));

        let source = "def render(\n    path,\n):\n    return open(path).read()\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 4);
    }

    #[test]
    fn scan_follows_sources_through_assignments() {
        let source =
            "import os\npath = os.getenv(\"EXPORT_PATH\")\ndest = path\nopen(dest, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
        assert!(findings[0].message.contains("environment variable"));
        assert!(findings[0].message.contains("dest"));

        let source = "import argparse\nparser = argparse.ArgumentParser()\nparser.add_argument(\"--output\", required=True)\nargs = parser.parse_args()\ndest = args.output\nopen(dest, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 6);
        assert!(findings[0].message.contains("command-line argument"));
        assert!(findings[0].message.contains("dest"));

        // Provenance is kept even when the target name is not path-like:
        // the sink decides whether the value is used as a path.
        let source = "import os\np = os.getenv(\"EXPORT\")\nopen(p)\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert!(findings[0].message.contains("environment variable"));
    }

    #[test]
    fn sink_checks_path_operand_not_payload() {
        // An environment value used as file contents is not a destination.
        let source = "func writeReport(path string) error {\n\treturn os.WriteFile(\"report.txt\", []byte(os.Getenv(\"TITLE\")), 0o644)\n}\n";
        assert!(scan_path_traversal(source).is_empty());

        // The same source supplying the destination is still reported.
        let source = "func writeReport(path string) error {\n\treturn os.WriteFile(os.Getenv(\"TARGET\"), []byte(path), 0o644)\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("environment variable"));
    }

    #[test]
    fn scan_bounds_conditional_snapshot_memory_on_semicolon_chains() {
        let mut source = String::from("import sys\n");
        for i in 0..200 {
            source.push_str(&format!("p{i} = sys.argv[1]\n"));
        }
        source.push_str(&"if cond: x = 1; ".repeat(200));
        let findings = scan_path_traversal(&source);
        assert!(
            findings.iter().any(|f| f
                .message
                .contains("conditional provenance state budget exceeded")),
            "expected incomplete conditional state finding, got {findings:?}"
        );
    }

    #[test]
    fn scan_bounds_repeated_angle_lookahead_work() {
        let mut payload = String::from("fs.writeFileSync(");
        payload.push_str(&"a<".repeat(8000));
        payload.push_str("path, data)");
        let start = Instant::now();
        let findings = scan_path_traversal(&payload);
        assert!(
            start.elapsed() < Duration::from_secs(2),
            "scan took too long: {:?}",
            start.elapsed()
        );
        assert!(
            findings.is_empty()
                || findings
                    .iter()
                    .any(|f| f.message.contains("scan incomplete")),
            "unexpected findings: {findings:?}"
        );
    }

    #[test]
    fn sink_collection_deduplicates_and_bounds_overlapping_work() {
        let duplicate = "OpenOptions OpenOptions";
        let (sinks, truncated) = sink_operation(duplicate, duplicate, false);
        assert_eq!(sinks.len(), 1);
        assert!(!truncated);

        let nested = format!("{}path{}", "fs.readFileSync(".repeat(400), ")".repeat(400));
        let (sinks, truncated) = sink_operation(&nested, &nested, false);
        assert!(sinks.len() <= MAX_SINK_CALLS_PER_STATEMENT);
        assert!(truncated);
        let operand_bytes: usize = sinks.iter().map(|sink| sink.operands.len()).sum();
        assert!(operand_bytes <= MAX_SINK_CALLS_PER_STATEMENT * nested.len());
        let findings = scan_path_traversal(&nested);
        assert!(
            findings
                .iter()
                .any(|finding| finding.message.contains("scan incomplete")),
            "{findings:?}"
        );

        // Once full, repeated matches for a fallback sink that was already
        // collected remain duplicates rather than truncation.
        let malformed = "fs.writeFileSync(fs.writeFileSync(";
        let mut capped = malformed.to_owned();
        for index in 0..255 {
            capped.push_str(&format!(";fs.writeFileSync(path{index},data);"));
        }
        capped.push_str(malformed);
        let (sinks, truncated) = sink_operation(&capped, &capped, false);
        assert_eq!(sinks.len(), MAX_SINK_CALLS_PER_STATEMENT);
        assert!(!truncated, "{:?}", sinks.len());
    }

    #[test]
    fn fixed_path_write_does_not_hide_independent_construction() {
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nfs.writeFileSync(\"fixed.txt\", data), Path::new(path);\n";
        let findings = scan_path_traversal(source);
        assert!(
            findings.iter().any(|finding| {
                finding.line == 3
                    && finding.severity == "medium"
                    && finding.message.contains("construction")
                    && finding.message.contains("path")
            }),
            "{findings:?}"
        );

        // A constructor inside the write's selected path operand is already
        // covered by that write and does not need a duplicate construction.
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nfs.writeFileSync(Path::new(path), data);\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");

        // Skipping a nested first constructor must not stop the search before
        // a later independent constructor in the same statement.
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nfs.writeFileSync(Path::new(\"fixed\"), data), Path::new(path);\n";
        let findings = scan_path_traversal(source);
        assert!(
            findings.iter().any(|finding| {
                finding.line == 3
                    && finding.severity == "medium"
                    && finding.message.contains("construction")
            }),
            "{findings:?}"
        );

        // A constructor that is canonicalized in place is represented by the
        // transformed assignment result rather than as a separate medium hit.
        let source = "const opts = parseArgs(argv);\nconst path = opts.output;\nconst clean = Path::new(path).canonicalize()?;\nfs.writeFileSync(clean, data);\n";
        let findings = scan_path_traversal(source);
        assert!(
            !findings.iter().any(|finding| finding.severity == "medium"),
            "{findings:?}"
        );
    }

    #[test]
    fn openfile_and_open_modes_classified_from_call() {
        let source =
            "func read(path string) {\n\tf, _ := os.OpenFile(path, os.O_RDONLY, 0)\n\t_ = f\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 2);

        // r+ permits writes, so the call is a write sink.
        let source = "def f(path):\n    handle = open(path, \"r+\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");

        // A mode mentioned only in a comment does not turn a read into a write.
        let source = "def f(path):\n    open(path)  # use \"w\" for writes\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
    }

    #[test]
    fn log_only_checks_do_not_mark_paths_safe() {
        // Logging the result of a check does not constrain the path.
        let source = "import os\ndef f(path):\n    logger.info(os.path.isabs(path))\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);

        // An unrelated identifier containing a sanitizer-like word on the
        // same line no longer suppresses the finding.
        let source = "def f(path, valid_data):\n    total = valid_data\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].line, 3);
    }

    #[test]
    fn source_reassignment_resets_validation_state() {
        let source = "def save(path, allowed_paths):\n    if path not in allowed_paths:\n        raise ValueError(\"bad path\")\n    path = os.getenv(\"EXPORT_PATH\")\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].line, 5);
        assert!(findings[0].message.contains("environment variable"));

        // A segment after a semicolon still belongs to the indented
        // conditional block on its physical line.
        let source =
            "def save(path):\n    if ok:\n        pass; path = \"fixed\"\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].line, 4);
        assert!(findings[0].message.contains("path"));

        let source = "def save(path):\n    if ok: pass; path = \"fixed\"\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].line, 3);
        assert!(findings[0].message.contains("path"));

        // Plain Python imports select Python suite handling even without
        // another Python-specific construct in the probe output.
        let source =
            "import sys\npath = sys.argv[1]\nif False: pass; path = \"fixed\"\nopen(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].line, 4);
        assert!(findings[0].message.contains("path"));

        // A continued Python from-import is classified as a complete
        // statement before it can veto a separate plain import.
        let source = "import sys\nfrom pathlib \\\n    import (Path)\npath = sys.argv[1]\nif False: pass; path = \"fixed\"\nopen(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].line, 6);
        assert!(findings[0].message.contains("path"));
    }

    #[test]
    fn indexed_cli_arguments_are_tracked() {
        let source = "args = vars(parser.parse_args())\nopen(args[\"output\"], \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert!(findings[0].message.contains("command-line argument"));
        assert!(findings[0].message.contains("output"));
    }

    #[test]
    fn multiline_strings_are_masked_across_lines() {
        // Python triple-quoted docstring containing a code example.
        let source = "def render(path):\n    \"\"\"\n    Example: open(path, \"w\")\n    \"\"\"\n    return open(path).read()\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 5);

        // Go multiline backtick string.
        let source = "var path = os.Getenv(\"P\")\ndocs := `example:\nopen(path, \"w\")\n`\nos.Create(path)\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 5);
    }

    #[test]
    fn line_comments_do_not_start_block_comments() {
        let source = "func f(path string) {\n\t// example: /*\n\tos.Create(path)\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);
    }

    #[test]
    fn single_quotes_follow_language_rules() {
        // Python single-quoted strings mask their full contents.
        let source =
            "def render(path):\n    snippet = 'open(path, \"w\")'\n    return open(path).read()\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 3);

        // Rust labels stay visible and char literals are masked, so a '#'
        // literal no longer hides the rest of the line.
        let source = "fn f(path: &str) {\n    let _ = 'a:{'#';}; fs::write(path, b\"data\");\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
    }

    #[test]
    fn scan_checks_each_open_call_in_statement() {
        let source = "def render(path):\n    with open(\"template.txt\") as src, open(path, \"w\") as dst:\n        pass\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
    }

    #[test]
    fn open_binds_file_and_mode_keywords() {
        let source = "def f(path):\n    handle = open(file=path, mode=\"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");

        let source = "def f(path):\n    handle = open(mode=\"w\", file=path)\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");

        let source = "def f(path):\n    handle = open(file=path)\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
    }

    #[test]
    fn python_comparisons_do_not_nest_arguments() {
        let source = "def f(path, n):\n    handle = open(path if n < 2 else \"fixed\", \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
    }

    #[test]
    fn comments_do_not_select_the_language() {
        let source = "func f(path string) {\n\t// copied from documentation: os.Create(path)\n\tos.Create(path)\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);
    }

    #[test]
    fn keyword_name_is_not_the_path_operand() {
        let source = "def f(file, path):\n    handle = open(mode=\"w\", file=\"fixed.txt\")\n    handle2 = open(mode=\"w\", file=path)\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);
    }

    #[test]
    fn ignored_predicate_assignment_does_not_mark_path_safe() {
        let source =
            "import os\ndef f(path):\n    checked = os.path.isabs(path)\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
    }

    #[test]
    fn literal_reassignment_clears_tracked_provenance() {
        let source = "import os\npath = os.getenv(\"EXPORT_PATH\")\ndest = path\ndest = \"fixed.txt\"\nopen(dest, \"w\")\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn findings_use_the_sinks_line_not_the_statements() {
        let source = "def render(path):\n    result = (\n        open(path, \"w\")\n    )\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);
    }

    #[test]
    fn negated_dotdot_check_is_not_validation() {
        let source = "def f(path):\n    if \"..\" not in path.split(\"/\"):\n        raise ValueError(\"safe path\")\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
    }

    #[test]
    fn alias_cannot_restore_sanitized_state_over_new_source() {
        let source = "def save(path, allowed_paths):\n    if path not in allowed_paths:\n        raise ValueError(\"bad path\")\n    checked = path\n    path = checked + \"/\" + os.getenv(\"EXPORT_PATH\", \"\")\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 6);
        assert!(findings[0].message.contains("environment variable"));
    }

    #[test]
    fn triple_single_quoted_strings_are_masked() {
        let source = "def render(path):\n    \'\'\'\n    Example: open(path, \"w\")\n    \'\'\'\n    return open(path).read()\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 5);

        // Triple quotes are resolved before JavaScript template probing, so
        // a backtick inside valid Python literal text cannot mask the rest
        // of the file through EOF.
        let source =
            "r\"\"\"\n`example\\`\n\"\"\"\nimport sys\npath = sys.argv[1]\nopen(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 6);
    }

    #[test]
    fn dotdot_negation_is_checked_on_its_own_comparison() {
        // The "not in" belongs to mode; the ".." rejection is still valid.
        let source = "def f(path, mode):\n    if \"..\" in path.split(\"/\") or mode not in (\"r\", \"w\"):\n        raise ValueError(\"bad\")\n    open(path, \"w\")\n";
        assert!(scan_path_traversal(source).is_empty());

        // A negated ".." comparison still permits traversal.
        let source = "def f(path):\n    if \"..\" not in path.split(\"/\"):\n        raise ValueError(\"safe path\")\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
    }

    #[test]
    fn method_receiver_is_found_across_whitespace() {
        let source =
            "def f(path):\n    path .write_text(\"data\")\n    path. write_text(\"data\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 2);
        assert_eq!(findings[0].line, 2);
        assert_eq!(findings[1].line, 3);
        assert!(findings.iter().all(|finding| finding.severity == "high"));
    }

    #[test]
    fn conditional_literal_overwrite_keeps_provenance() {
        let source = "def render(path):\n    if preview:\n        path = \"preview.txt\"\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);

        // A conditional transformed alias may not execute, so it cannot make
        // every incoming path reaching the later file call sanitized.
        let source = "import sys\npath = sys.argv[1]\nif preview: pass; path = os.path.normpath(path)\nopen(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1, "{findings:?}");
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);

        // Within the branch itself the assignment definitely precedes the
        // file call, so the active branch-local value is sanitized.
        let source = "def save(path):\n    if preview:\n        path = sanitize(path)\n        open(path, \"w\")\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn dotdot_window_handles_multibyte_characters() {
        let source = "def f(path):\n    if \"é\" == \"xxxxxxxxxxxxxxxxxxx\" and \"..\" in path:\n        raise ValueError()\n    open(path, \"w\")\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn receiver_walk_does_not_cross_operators() {
        // `path` only controls whether the call runs; `fixed` is the receiver.
        let source = "def f(path, fixed):\n    path and fixed.write_text(\"data\")\n";
        assert!(scan_path_traversal(source).is_empty());

        // Whitespace around the dot is still accepted.
        let source = "def f(path):\n    path .write_text(\"data\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
    }

    #[test]
    fn fstring_inner_strings_are_masked() {
        // A string constant inside the replacement expression is not code.
        let source = "def f(path):\n    banner = f\"{'open(path)'}\"\n";
        assert!(scan_path_traversal(source).is_empty());

        // A quoted brace no longer terminates the expression early.
        let source = "def f(path):\n    banner = f\"{'}' + open(path, 'w').name}\"\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
    }

    #[test]
    fn nested_fstring_replacement_fields_stay_visible() {
        // A nested f-string is code, not a masked constant.
        let source = "def f(path):\n    banner = f\"{f'{open(path)}'}\"\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 2);

        // Ordinary nested string constants are still masked.
        let source = "def f(path):\n    banner = f\"{'{open(path)}'}\"\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn fstring_inner_string_newlines_preserve_line_numbers() {
        let source =
            "def f(path):\n    banner = f\"\"\"{'''first\nsecond'''}\"\"\"\n    open(path, \"w\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
    }

    #[test]
    fn fstring_format_specifications_are_masked() {
        // Format-specification text is literal, not code.
        let source = "def f(path, value):\n    banner = f\"{f'{value:os.open(path)}'}\"\n";
        assert!(scan_path_traversal(source).is_empty());

        let source = "def f(path, value):\n    banner = f\"{value:os.open(path)}\"\n";
        assert!(scan_path_traversal(source).is_empty());

        // A replacement field inside the specification is executable code.
        let source = "def f(path, value):\n    banner = f\"{f'{value:{open(path)}}'}\"\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "medium");
        assert_eq!(findings[0].line, 2);

        // Colons inside brackets are expressions, not specifications.
        let source = "def f(items):\n    banner = f\"{items[0:2]}\"\n";
        assert!(scan_path_traversal(source).is_empty());

        // Dict braces in a field are expression brackets; the value
        // expression stays visible.
        let source = "def f(path):\n    banner = f\"{ {'x': open(path, 'w')} }\"\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);
    }

    #[test]
    fn fstring_replacement_fields_stay_visible() {
        let source = "def render(path):\n    banner = f\"writing to {open(path, 'w').name}\"\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 2);

        // The same text without the f prefix is inert literal text.
        let source = "def render(path):\n    banner = \"writing to {open(path, 'w').name}\"\n";
        assert!(scan_path_traversal(source).is_empty());
    }

    #[test]
    fn method_sinks_take_the_receiver_as_the_path() {
        let source = "from pathlib import Path\nimport os\nPath(\"fixed.txt\").write_text(os.getenv(\"TITLE\"))\nPath(os.getenv(\"TARGET\")).write_text(\"data\")\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
        assert!(findings[0].message.contains("environment variable"));
    }

    #[test]
    fn escaped_newlines_preserve_line_numbers() {
        let source =
            "def f(path):\n    banner = \"line one, \\\nline two\"\n    os.makedirs(path)\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 4);
    }

    #[test]
    fn parent_segment_rejection_requires_quoted_literal() {
        // The quoted ".." literal survives masking for the rejection check.
        let source = "import os\ndef f(path):\n    if \"..\" in path.split(os.sep):\n        raise ValueError(\"traversal\")\n    open(path, \"w\")\n";
        assert!(scan_path_traversal(source).is_empty());

        // A slice range like [..1] is not traversal rejection.
        let source =
            "fn f(path: &str) {\n    let first = &path[..1];\n    fs::write(path, b\"data\")\n}\n";
        let findings = scan_path_traversal(source);
        assert_eq!(findings.len(), 1);
        assert_eq!(findings[0].severity, "high");
        assert_eq!(findings[0].line, 3);
    }

    #[tokio::test]
    async fn scan_endpoint_requires_auth_and_reports_findings() {
        let response = app(test_state())
            .oneshot(request("/v1/scan", None))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::UNAUTHORIZED);

        let response = app(test_state())
            .oneshot(
                axum::http::Request::post("/v1/scan")
                    .header(header::AUTHORIZATION, "Bearer test-token")
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(
                        r#"{"source":"path = os.Getenv(\"EXPORT_PATH\")\nos.WriteFile(path, data, 0o644)\n"}"#,
                    ))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        let body = response.into_body().collect().await.unwrap().to_bytes();
        let parsed: serde_json::Value = serde_json::from_slice(body.as_ref()).unwrap();
        assert_eq!(parsed["findings"][0]["severity"], "high");
        assert_eq!(parsed["findings"][0]["line"], 2);
        assert!(parsed["findings"][0]["message"]
            .as_str()
            .unwrap()
            .contains("path traversal"));

        let response = app(test_state())
            .oneshot(
                axum::http::Request::post("/v1/scan")
                    .header(header::AUTHORIZATION, "Bearer test-token")
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(r#"{"source":""}"#))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        let body = response.into_body().collect().await.unwrap().to_bytes();
        assert_eq!(body.as_ref(), br#"{"findings":[]}"#);
    }

    #[tokio::test]
    async fn validation_requires_bearer_authentication() {
        let response = app(test_state())
            .oneshot(request("/v1/validate", None))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
        assert!(response.headers().contains_key("x-request-id"));
    }

    #[tokio::test]
    async fn validation_rejects_unsupported_content_types_without_leaking_details() {
        let response = app(test_state())
            .oneshot(
                axum::http::Request::post("/v1/validate")
                    .header(header::AUTHORIZATION, "Bearer test-token")
                    .header(header::CONTENT_TYPE, "text/plain")
                    .body(Body::from(r#"{"command":"git diff --check"}"#))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::UNSUPPORTED_MEDIA_TYPE);
    }

    #[test]
    fn token_configuration_matches_header_constraints() {
        assert!(validate_token("café").is_err());
        assert!(validate_token("token-with-trailing-space ").is_err());
        assert!(validate_token("usable-token").is_ok());
    }

    #[tokio::test]
    async fn bearer_scheme_is_case_insensitive_and_allows_multiple_spaces() {
        let response = app(test_state())
            .oneshot(
                axum::http::Request::post("/v1/validate")
                    .header(header::AUTHORIZATION, "bEaReR   test-token")
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(r#"{"command":"git diff --check"}"#))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::OK);
    }

    #[tokio::test]
    async fn admin_routes_require_auth_and_rotate_without_returning_token() {
        let state = test_state();
        let response = app(state.clone())
            .oneshot(request("/v1/admin/token/rotate", None))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
        let response = app(state.clone())
            .oneshot(request("/v1/admin/token/rotate", Some("test-admin-token")))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        let body = response.into_body().collect().await.unwrap().to_bytes();
        assert_eq!(body.as_ref(), br#"{"status":"rotated"}"#);
        assert!(!state.token.read().unwrap().is_empty());
        assert_ne!(state.token.read().unwrap().as_ref(), "test-token");
        assert!(!state.audit.lock().unwrap()[0].request_id.is_empty());
    }

    #[tokio::test]
    async fn admin_revoke_and_reload_are_protected_and_do_not_log_plaintext() {
        let state = test_state();
        let response = app(state.clone())
            .oneshot(request("/v1/admin/token/revoke", Some("test-admin-token")))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        assert!(state.token.read().unwrap().is_empty());
        {
            let audit = state.audit.lock().unwrap();
            assert_eq!(audit[0].event, "token_revoked");
            assert!(audit
                .iter()
                .all(|event| !event.request_id.contains("test-token")));
        }
        let response = app(state)
            .oneshot(request("/v1/admin/token/reload", Some("test-admin-token")))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    }

    #[tokio::test]
    async fn validation_token_cannot_authorize_admin_mutation() {
        let state = test_state();
        let response = app(state.clone())
            .oneshot(request("/v1/admin/token/revoke", Some("test-token")))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
        assert_eq!(state.token.read().unwrap().as_ref(), "test-token");
    }

    #[tokio::test]
    async fn audit_uses_server_generated_request_id_and_preserves_response_correlation() {
        let state = test_state();
        let mut request = request("/v1/admin/token/rotate", Some("test-admin-token"));
        request
            .headers_mut()
            .insert("x-request-id", "operator-42".parse().unwrap());
        let response = app(state.clone()).oneshot(request).await.unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        assert_eq!(
            response.headers().get("x-request-id").unwrap(),
            "operator-42"
        );
        assert_ne!(state.audit.lock().unwrap()[0].request_id, "operator-42");
        assert!(state.audit.lock().unwrap()[0]
            .request_id
            .starts_with("audit-"));
    }

    #[tokio::test]
    async fn rate_limit_returns_too_many_requests() {
        let state = test_state();
        let service = app(state);
        for _ in 0..RATE_LIMIT_REQUESTS {
            let _ = service
                .clone()
                .oneshot(
                    axum::http::Request::get("/healthz")
                        .body(Body::empty())
                        .unwrap(),
                )
                .await
                .unwrap();
        }
        let response = service
            .oneshot(
                axum::http::Request::get("/healthz")
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::TOO_MANY_REQUESTS);
    }

    #[test]
    fn equivalent_authorization_headers_share_a_bucket() {
        let first = HeaderMap::from_iter([(
            header::AUTHORIZATION,
            HeaderValue::from_static("Bearer same-token"),
        )]);
        let equivalent = HeaderMap::from_iter([(
            header::AUTHORIZATION,
            HeaderValue::from_static("bEaReR   same-token"),
        )]);
        assert_eq!(authorization_hash(&first), authorization_hash(&equivalent));
    }

    #[tokio::test]
    async fn equivalent_bearer_forms_share_the_admin_quota() {
        let service = app(test_state());
        for index in 0..RATE_LIMIT_REQUESTS {
            let authorization = if index % 2 == 0 {
                "Bearer test-admin-token"
            } else {
                "bEaReR   test-admin-token"
            };
            let response = service
                .clone()
                .oneshot(
                    axum::http::Request::post("/v1/admin/token/rotate")
                        .header(header::AUTHORIZATION, authorization)
                        .body(Body::empty())
                        .unwrap(),
                )
                .await
                .unwrap();
            assert_eq!(response.status(), StatusCode::OK);
        }
        let response = service
            .oneshot(
                axum::http::Request::post("/v1/admin/token/rotate")
                    .header(header::AUTHORIZATION, "bEaReR   test-admin-token")
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::TOO_MANY_REQUESTS);
    }

    #[test]
    fn failed_credentials_share_the_aggregate_bucket() {
        let limiter = Mutex::new(RateLimitState {
            window_started: Instant::now(),
            requests: 0,
        });
        for _ in 0..RATE_LIMIT_REQUESTS {
            check_rate_limit(&limiter).unwrap();
        }
        assert!(matches!(
            check_rate_limit(&limiter),
            Err(ApiError::RateLimited)
        ));
    }

    #[test]
    fn failed_credentials_are_limited_across_both_authentication_wrappers() {
        let state = test_state();
        for index in 0..RATE_LIMIT_REQUESTS {
            let headers = HeaderMap::from_iter([(
                header::AUTHORIZATION,
                HeaderValue::from_str(&format!("Bearer invalid-{index}"))
                    .expect("test header is valid"),
            )]);
            let result = if index % 2 == 0 {
                authenticate_with_failure_limit(&headers, &state)
            } else {
                admin_authenticate_with_failure_limit(&headers, &state)
            };
            assert!(matches!(result, Err(ApiError::Unauthorized)));
        }
        let headers = HeaderMap::from_iter([(
            header::AUTHORIZATION,
            HeaderValue::from_static("Bearer invalid-final"),
        )]);
        assert!(matches!(
            authenticate_with_failure_limit(&headers, &state),
            Err(ApiError::RateLimited)
        ));
        assert!(matches!(
            admin_authenticate_with_failure_limit(&headers, &state),
            Err(ApiError::RateLimited)
        ));
        let validation_headers = HeaderMap::from_iter([(
            header::AUTHORIZATION,
            HeaderValue::from_static("Bearer test-token"),
        )]);
        let admin_headers = HeaderMap::from_iter([(
            header::AUTHORIZATION,
            HeaderValue::from_static("Bearer test-admin-token"),
        )]);
        assert!(authenticate_with_failure_limit(&validation_headers, &state).is_ok());
        assert!(admin_authenticate_with_failure_limit(&admin_headers, &state).is_ok());
    }

    #[tokio::test]
    async fn validation_budget_remains_aggregate_across_credential_cutover() {
        let state = test_state();
        let service = app(state.clone());
        for _ in 0..RATE_LIMIT_REQUESTS {
            let response = service
                .clone()
                .oneshot(request("/v1/validate", Some("test-token")))
                .await
                .unwrap();
            assert_ne!(response.status(), StatusCode::TOO_MANY_REQUESTS);
        }
        replace_token(&state, "replacement-token".to_owned()).unwrap();
        let response = service
            .oneshot(request("/v1/validate", Some("replacement-token")))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::TOO_MANY_REQUESTS);
    }

    #[tokio::test]
    async fn credential_rate_limit_refusal_does_not_consume_aggregate_budget() {
        let state = test_state();
        let authorization_id = authorization_hash(&HeaderMap::from_iter([(
            header::AUTHORIZATION,
            HeaderValue::from_static("Bearer test-token"),
        )]));
        for _ in 0..RATE_LIMIT_REQUESTS {
            check_keyed_rate_limit(&state.validation_rate_limit, authorization_id).unwrap();
        }
        {
            let mut aggregate = state.validation_aggregate_rate_limit.lock().unwrap();
            aggregate.window_started = Instant::now() - RATE_LIMIT_WINDOW;
            aggregate.requests = 0;
        }
        let response = app(state.clone())
            .oneshot(request("/v1/validate", Some("test-token")))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::TOO_MANY_REQUESTS);
        assert_eq!(
            state
                .validation_aggregate_rate_limit
                .lock()
                .unwrap()
                .requests,
            0
        );

        {
            let mut buckets = state.validation_rate_limit.lock().unwrap();
            buckets.get_mut(&authorization_id).unwrap().window_started =
                Instant::now() - RATE_LIMIT_WINDOW;
        }
        let response = app(state.clone())
            .oneshot(request("/v1/validate", Some("test-token")))
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::BAD_REQUEST);
        assert_eq!(
            state
                .validation_aggregate_rate_limit
                .lock()
                .unwrap()
                .requests,
            1
        );
    }

    #[test]
    fn keyed_rate_limits_isolate_authorization_identities() {
        let limiter = Mutex::new(HashMap::new());
        let first = authorization_hash(&HeaderMap::from_iter([(
            header::AUTHORIZATION,
            HeaderValue::from_static("Bearer first"),
        )]));
        let second = authorization_hash(&HeaderMap::from_iter([(
            header::AUTHORIZATION,
            HeaderValue::from_static("Bearer second"),
        )]));
        for _ in 0..RATE_LIMIT_REQUESTS {
            check_keyed_rate_limit(&limiter, first).unwrap();
        }
        assert!(matches!(
            check_keyed_rate_limit(&limiter, first),
            Err(ApiError::RateLimited)
        ));
        assert!(check_keyed_rate_limit(&limiter, second).is_ok());
    }

    #[test]
    fn keyed_rate_limit_expires_and_cleans_up_buckets() {
        let limiter = Mutex::new(HashMap::from([(
            7,
            RateLimitState {
                window_started: Instant::now() - RATE_LIMIT_WINDOW,
                requests: RATE_LIMIT_REQUESTS,
            },
        )]));
        assert!(check_keyed_rate_limit(&limiter, 8).is_ok());
        assert_eq!(limiter.lock().unwrap().len(), 1);
        assert!(check_keyed_rate_limit(&limiter, 7).is_ok());
    }

    #[test]
    fn keyed_rate_limit_evicts_oldest_bucket_at_bound() {
        let now = Instant::now();
        let mut buckets = HashMap::new();
        for key in 0..MAX_RATE_LIMIT_BUCKETS as u64 {
            buckets.insert(
                key,
                RateLimitState {
                    window_started: now - Duration::from_nanos(key + 1),
                    requests: 1,
                },
            );
        }
        let limiter = Mutex::new(buckets);
        check_keyed_rate_limit(&limiter, MAX_RATE_LIMIT_BUCKETS as u64).unwrap();
        let buckets = limiter.lock().unwrap();
        assert_eq!(buckets.len(), MAX_RATE_LIMIT_BUCKETS);
        assert!(buckets.contains_key(&(MAX_RATE_LIMIT_BUCKETS as u64)));
        assert!(!buckets.contains_key(&(MAX_RATE_LIMIT_BUCKETS as u64 - 1)));
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn keyed_rate_limit_updates_are_atomic_under_concurrency() {
        let limiter = Arc::new(Mutex::new(HashMap::new()));
        let mut tasks = Vec::new();
        for _ in 0..(RATE_LIMIT_REQUESTS as usize + 10) {
            let limiter = Arc::clone(&limiter);
            tasks.push(tokio::spawn(async move {
                check_keyed_rate_limit(&limiter, 42).is_ok()
            }));
        }
        let mut accepted = 0;
        for task in tasks {
            if task.await.unwrap() {
                accepted += 1;
            }
        }
        assert_eq!(accepted, RATE_LIMIT_REQUESTS as usize);
        assert_eq!(
            limiter.lock().unwrap().get(&42).unwrap().requests,
            RATE_LIMIT_REQUESTS + 10
        );
    }

    #[tokio::test]
    async fn health_is_public_but_oversized_requests_are_rejected() {
        let response = app(test_state())
            .oneshot(
                axum::http::Request::get("/healthz")
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        let response = app(test_state())
            .oneshot(
                axum::http::Request::post("/v1/validate")
                    .header(header::AUTHORIZATION, "Bearer test-token")
                    .header(header::CONTENT_TYPE, "application/json")
                    .header(header::CONTENT_LENGTH, MAX_REQUEST_BODY_BYTES + 1)
                    .body(Body::from(format!(
                        r#"{{"command":"{}"}}"#,
                        "a".repeat(MAX_REQUEST_BODY_BYTES)
                    )))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::PAYLOAD_TOO_LARGE);
    }
}
