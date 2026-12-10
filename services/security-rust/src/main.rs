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

const MAX_REQUEST_BODY_BYTES: usize = 16 * 1024;
const MAX_COMMAND_BYTES: usize = 4 * 1024;
const REQUEST_TIMEOUT: Duration = Duration::from_secs(5);
const RATE_LIMIT_WINDOW: Duration = Duration::from_secs(1);
const RATE_LIMIT_REQUESTS: u64 = 30;
const MAX_AUDIT_EVENTS: usize = 1024;
const MAX_RATE_LIMIT_BUCKETS: usize = 1024;
const AUTH_ENV: &str = "VERIFORGE_SECURITY_TOKEN";
const ADMIN_AUTH_ENV: &str = "VERIFORGE_SECURITY_ADMIN_TOKEN";

#[derive(Clone)]
struct AppState {
    token: Arc<RwLock<Arc<str>>>,
    admin_token: Arc<RwLock<Option<Arc<str>>>>,
    validation_aggregate_rate_limit: Arc<Mutex<RateLimitState>>,
    validation_rate_limit: Arc<Mutex<RateLimitBuckets>>,
    admin_rate_limit: Arc<Mutex<RateLimitBuckets>>,
    auth_failure_rate_limit: Arc<Mutex<RateLimitState>>,
    public_rate_limit: Arc<Mutex<RateLimitState>>,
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
    Ok(Json(ScanResponse {
        findings: scan_path_traversal(&request.source),
    }))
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
// paths are not reported.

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
];
const PATH_SINK_CONSTRUCTION_MARKERS: &[&str] = &[
    "Path::new(",
    "PathBuf::from(",
    "filepath.Join(",
    "path.Join(",
    ".join(",
];
const PATH_OPEN_WRITE_MODE_MARKERS: &[&str] = &[
    "\"w", "'w", "\"a", "'a", "\"x", "'x", "O_WRONLY", "O_RDWR", "O_CREAT",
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
    "valid",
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

fn scan_path_traversal(source: &str) -> Vec<ScanFinding> {
    let mut tracked: Vec<TrackedPath> = Vec::new();
    let mut findings: Vec<ScanFinding> = Vec::new();
    let mut in_block_comment = false;
    for (index, raw_line) in source.split('\n').enumerate() {
        let line_number = index + 1;
        let mut text = strip_string_literals(raw_line);
        if in_block_comment {
            match text.find("*/") {
                Some(end) => {
                    text = text[end + 2..].to_owned();
                    in_block_comment = false;
                }
                None => continue,
            }
        }
        while let Some(start) = text.find("/*") {
            match text[start..].find("*/") {
                Some(offset) => {
                    let end = start + offset + 2;
                    text = format!("{}{}", &text[..start], &text[end..]);
                }
                None => {
                    text = text[..start].to_owned();
                    in_block_comment = true;
                    break;
                }
            }
        }
        let code = strip_line_comments(&text);
        let trimmed = code.trim();
        if trimmed.is_empty() {
            continue;
        }
        let lower = trimmed.to_ascii_lowercase();
        let has_sanitizer = PATH_SANITIZER_MARKERS
            .iter()
            .any(|marker| lower.contains(marker))
            || rejects_parent_segments(trimmed);
        if has_sanitizer {
            for variable in tracked.iter_mut() {
                if mentions_word(trimmed, &variable.name) {
                    variable.sanitized = true;
                }
            }
        }
        track_user_controlled_paths(trimmed, raw_line, line_number, has_sanitizer, &mut tracked);
        if let Some((severity, operation)) = sink_operation(trimmed, raw_line) {
            if !has_sanitizer {
                if let Some(finding) =
                    describe_flow(trimmed, line_number, severity, operation, &tracked)
                {
                    findings.push(finding);
                }
            }
        }
    }
    findings
}

fn rejects_parent_segments(code: &str) -> bool {
    code.contains("..")
        && PATH_DOTDOT_REJECTION_HINTS
            .iter()
            .any(|hint| code.contains(hint))
}

fn sink_operation(code: &str, raw: &str) -> Option<(&'static str, &'static str)> {
    if PATH_SINK_WRITE_MARKERS
        .iter()
        .any(|marker| code.contains(marker))
    {
        return Some(("high", "write"));
    }
    if contains_word_open(code) {
        let write_mode = PATH_OPEN_WRITE_MODE_MARKERS
            .iter()
            .any(|marker| raw.contains(marker));
        return Some(if write_mode {
            ("high", "write")
        } else {
            ("medium", "read")
        });
    }
    if PATH_SINK_READ_MARKERS
        .iter()
        .any(|marker| code.contains(marker))
    {
        return Some(("medium", "read"));
    }
    if PATH_SINK_CONSTRUCTION_MARKERS
        .iter()
        .any(|marker| code.contains(marker))
    {
        return Some(("medium", "construction"));
    }
    None
}

fn contains_word_open(code: &str) -> bool {
    let bytes = code.as_bytes();
    let mut search = 0;
    while let Some(offset) = code[search..].find("open(").map(|found| found + search) {
        let before = if offset == 0 { b' ' } else { bytes[offset - 1] };
        if !before.is_ascii_alphanumeric() && before != b'_' && before != b':' {
            return true;
        }
        search = offset + 4;
    }
    false
}

fn describe_flow(
    code: &str,
    line: usize,
    severity: &'static str,
    operation: &str,
    tracked: &[TrackedPath],
) -> Option<ScanFinding> {
    if let Some(kind) = direct_source_kind(code) {
        return Some(ScanFinding {
            severity,
            line,
            message: format!(
                "path traversal: an unsanitized {kind} value reaches a file {operation} \
                 at line {line} without validation, canonicalization, or an allowlist check"
            ),
        });
    }
    if let Some(name) = dotted_cli_mention(code) {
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
        .find(|variable| !variable.sanitized && mentions_word(code, &variable.name))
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
    raw_line: &str,
    line_number: usize,
    sanitized_line: bool,
    tracked: &mut Vec<TrackedPath>,
) {
    let assignment = parse_assignment_targets(code);
    if let (Some(attr), Some(targets)) = (dotted_cli_mention(code), assignment.as_ref()) {
        for target in targets {
            if *target == attr {
                push_tracked(
                    target,
                    "command-line argument",
                    line_number,
                    sanitized_line,
                    tracked,
                );
            }
        }
    }
    for (markers, kind) in [
        (PATH_SOURCE_ENV_MARKERS, "environment variable"),
        (PATH_SOURCE_CLI_MARKERS, "command-line argument"),
        (PATH_SOURCE_REQUEST_MARKERS, "request parameter"),
    ] {
        let Some(marker) = markers.iter().find(|marker| code.contains(*marker)) else {
            continue;
        };
        let unconditional = *marker == "os.Args" || *marker == "argv";
        if let Some(targets) = &assignment {
            let literal_path_like = first_quoted_value(raw_line, marker)
                .map(|value| is_path_like(&value))
                .unwrap_or(false);
            for target in targets {
                if is_path_like(target) || literal_path_like || unconditional {
                    push_tracked(target, kind, line_number, sanitized_line, tracked);
                }
            }
        } else if code.contains("StringVar") {
            if let Some(name) = identifier_after_ampersand(code) {
                let literal_path_like = first_quoted_value(raw_line, "StringVar")
                    .map(|value| is_path_like(&value))
                    .unwrap_or(false);
                if is_path_like(&name) || literal_path_like {
                    push_tracked(&name, kind, line_number, sanitized_line, tracked);
                }
            }
        }
    }
    track_function_parameters(code, line_number, sanitized_line, tracked);
}

fn push_tracked(
    name: &str,
    source_kind: &'static str,
    line_number: usize,
    sanitized: bool,
    tracked: &mut Vec<TrackedPath>,
) {
    if tracked.iter().any(|variable| variable.name == name) {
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

fn parse_assignment_targets(code: &str) -> Option<Vec<String>> {
    let mut text = code.trim();
    const PREFIXES: &[&str] = &["let ", "var ", "const ", "static ", "mut ", "pub "];
    loop {
        let mut changed = false;
        for prefix in PREFIXES {
            if text.starts_with(prefix) {
                text = text[prefix.len()..].trim_start();
                changed = true;
            }
        }
        if !changed {
            break;
        }
    }
    let separator = if let Some(position) = text.find(":=") {
        position
    } else {
        let position = text.find('=')?;
        let bytes = text.as_bytes();
        let before = bytes[position.saturating_sub(1)];
        let after = bytes.get(position + 1).copied().unwrap_or(b' ');
        if matches!(before, b'=' | b'!' | b'<' | b'>' | b':') || after == b'=' {
            return None;
        }
        position
    };
    let mut lhs = &text[..separator];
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
        None
    } else {
        Some(targets)
    }
}

fn dotted_cli_mention(code: &str) -> Option<String> {
    let bytes = code.as_bytes();
    for receiver in PATH_DOTTED_RECEIVERS {
        let mut search = 0;
        while let Some(offset) = code[search..].find(receiver).map(|found| found + search) {
            let boundary_ok = offset == 0 || !is_identifier_byte(bytes[offset - 1]);
            let rest = &code[offset + receiver.len()..];
            let attr = rest.strip_prefix('.').map(identifier_prefix).or_else(|| {
                rest.strip_prefix('[').and_then(|inner| {
                    quoted_value(inner).or_else(|| Some(identifier_prefix(inner)))
                })
            });
            if boundary_ok {
                if let Some(name) = attr {
                    if is_path_like(&name) {
                        return Some(name);
                    }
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

fn first_quoted_value(raw: &str, marker: &str) -> Option<String> {
    let start = raw.find(marker)? + marker.len();
    let rest = &raw[start..];
    let mut search = 0;
    while let Some(offset) = rest[search..].find(['"', '\'']).map(|found| found + search) {
        if let Some(value) = quoted_value(&rest[offset..]) {
            return Some(value);
        }
        search = offset + 1;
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

fn strip_string_literals(line: &str) -> String {
    let bytes = line.as_bytes();
    let mut output = Vec::with_capacity(bytes.len());
    let mut index = 0;
    while index < bytes.len() {
        let byte = bytes[index];
        if byte == b'"' || byte == b'`' {
            output.push(b' ');
            index += 1;
            while index < bytes.len() && bytes[index] != byte {
                if bytes[index] == b'\\' && index + 1 < bytes.len() {
                    output.push(b' ');
                    output.push(b' ');
                    index += 2;
                } else {
                    output.push(b' ');
                    index += 1;
                }
            }
            if index < bytes.len() {
                output.push(b' ');
                index += 1;
            }
        } else if byte == b'\'' {
            // A short quoted span ('x', '\n', '..') is a literal; a longer
            // one ('a str) is a lifetime annotation and stays visible.
            let mut closed = None;
            for offset in 1..=4 {
                if index + offset < bytes.len() && bytes[index + offset] == b'\'' {
                    closed = Some(offset);
                    break;
                }
            }
            match closed {
                Some(offset) => {
                    output.extend(std::iter::repeat_n(b' ', offset + 1));
                    index += offset + 1;
                }
                None => {
                    output.push(byte);
                    index += 1;
                }
            }
        } else {
            output.push(byte);
            index += 1;
        }
    }
    String::from_utf8_lossy(&output).into_owned()
}

fn strip_line_comments(stripped: &str) -> &str {
    let mut cut = stripped.len();
    if let Some(position) = stripped.find("//") {
        cut = cut.min(position);
    }
    if let Some(position) = stripped.find('#') {
        cut = cut.min(position);
    }
    &stripped[..cut]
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
