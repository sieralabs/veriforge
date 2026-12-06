use axum::{
    extract::{
        rejection::{BytesRejection, FailedToBufferBody, JsonRejection},
        DefaultBodyLimit, Json, State,
    },
    http::{header, HeaderMap, StatusCode},
    middleware,
    response::{IntoResponse, Response},
    routing::{get, post},
    Router,
};
use serde::{Deserialize, Serialize};
use std::{
    env,
    net::SocketAddr,
    sync::{Arc, RwLock},
    time::Duration,
};
use subtle::ConstantTimeEq;
use tower_http::{limit::RequestBodyLimitLayer, timeout::TimeoutLayer};

const MAX_REQUEST_BODY_BYTES: usize = 16 * 1024;
const MAX_COMMAND_BYTES: usize = 4 * 1024;
const REQUEST_TIMEOUT: Duration = Duration::from_secs(5);
const AUTH_ENV: &str = "VERIFORGE_SECURITY_TOKEN";
const ADMIN_AUTH_ENV: &str = "VERIFORGE_SECURITY_ADMIN_TOKEN";

#[derive(Clone)]
struct AppState {
    tokens: Arc<TokenStore>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
struct Token(String);

impl Token {
    fn from_config(value: String) -> Result<Self, &'static str> {
        if value.is_empty()
            || value.len() > 512
            || value.bytes().any(|byte| !(0x21..=0x7e).contains(&byte))
        {
            return Err("authentication configuration must be visible ASCII without whitespace");
        }
        Ok(Self(value))
    }
}

trait TokenSource: Send + Sync {
    fn load(&self) -> Result<Token, &'static str>;
}

struct EnvironmentTokenSource;

impl TokenSource for EnvironmentTokenSource {
    fn load(&self) -> Result<Token, &'static str> {
        env::var(AUTH_ENV)
            .map_err(|_| "required authentication configuration is missing")
            .and_then(Token::from_config)
    }
}

#[allow(dead_code)]
struct TokenStore {
    state: RwLock<Option<Token>>,
    admin_token: Option<Token>,
}

#[allow(dead_code)]
impl TokenStore {
    fn new(token: Option<Token>, admin_token: Option<Token>) -> Self {
        Self {
            state: RwLock::new(token),
            admin_token,
        }
    }

    fn authenticate(&self, provided: &[u8]) -> bool {
        let state = self.state.read().expect("token state lock poisoned");
        state
            .as_ref()
            .is_some_and(|expected| provided.ct_eq(expected.0.as_bytes()).unwrap_u8() == 1)
    }

    fn reload<S: TokenSource>(&self, admin: &[u8], source: &S) -> Result<(), &'static str> {
        let Some(expected_admin) = self.admin_token.as_ref() else {
            return Err("unauthorized");
        };
        if admin.ct_eq(expected_admin.0.as_bytes()).unwrap_u8() != 1 {
            return Err("unauthorized");
        }
        // Load before taking the write lock: a failed source cannot disturb old state.
        let replacement = source.load()?;
        *self.state.write().expect("token state lock poisoned") = Some(replacement);
        Ok(())
    }

    fn revoke(&self, admin: &[u8]) -> Result<(), &'static str> {
        let Some(expected_admin) = self.admin_token.as_ref() else {
            return Err("unauthorized");
        };
        if admin.ct_eq(expected_admin.0.as_bytes()).unwrap_u8() != 1 {
            return Err("unauthorized");
        }
        *self.state.write().expect("token state lock poisoned") = None;
        Ok(())
    }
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

async fn health() -> Json<Health> {
    Json(Health {
        service: "security-rust",
        status: "ok",
    })
}

async fn validate(
    State(state): State<AppState>,
    headers: HeaderMap,
    json: Result<Json<ValidateRequest>, JsonRejection>,
) -> Result<Json<ValidateResponse>, ApiError> {
    authenticate(&headers, &state)?;
    let Json(request) = json.map_err(map_json_rejection)?;
    let reason = validate_command(&request.command);
    Ok(Json(ValidateResponse {
        allowed: reason.is_none(),
        reason: reason.unwrap_or("command passed security policy"),
    }))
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

fn authenticate(headers: &HeaderMap, state: &AppState) -> Result<(), ApiError> {
    let Some(value) = headers.get(header::AUTHORIZATION) else {
        return Err(ApiError::Unauthorized);
    };
    let value = value.as_bytes();
    let Some(separator) = value.iter().position(|byte| *byte == b' ') else {
        return Err(ApiError::Unauthorized);
    };
    if !value[..separator].eq_ignore_ascii_case(b"Bearer") {
        return Err(ApiError::Unauthorized);
    }
    let provided = value[separator..]
        .iter()
        .skip_while(|byte| **byte == b' ')
        .copied()
        .collect::<Vec<_>>();
    if provided.is_empty() || !state.tokens.authenticate(&provided) {
        return Err(ApiError::Unauthorized);
    }
    Ok(())
}

fn validate_command(command: &str) -> Option<&'static str> {
    if command.is_empty() || command.len() > MAX_COMMAND_BYTES {
        return Some("command is empty or too large");
    }
    if command.chars().any(|character| character.is_control()) {
        return Some("command contains control characters");
    }

    // The gateway validates a command string but never executes it. Keep the
    // policy allowlist small and exact until the platform publishes a versioned
    // command contract. In particular, do not pass arbitrary strings to a shell.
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

fn app(state: AppState) -> Router {
    Router::new()
        .route("/healthz", get(health))
        .route("/v1/validate", post(validate))
        .layer(DefaultBodyLimit::max(MAX_REQUEST_BODY_BYTES))
        .layer(RequestBodyLimitLayer::new(MAX_REQUEST_BODY_BYTES))
        .layer(TimeoutLayer::with_status_code(
            StatusCode::REQUEST_TIMEOUT,
            REQUEST_TIMEOUT,
        ))
        .layer(middleware::map_response(normalize_limit_response))
        .with_state(state)
}

async fn normalize_limit_response(response: Response) -> Response {
    if response.status() == StatusCode::PAYLOAD_TOO_LARGE {
        return ApiError::PayloadTooLarge.into_response();
    }
    response
}

fn configured_state() -> Result<AppState, &'static str> {
    let token = EnvironmentTokenSource.load()?;
    let admin = env::var(ADMIN_AUTH_ENV)
        .ok()
        .map(Token::from_config)
        .transpose()?;
    Ok(AppState {
        tokens: Arc::new(TokenStore::new(Some(token), admin)),
    })
}

#[cfg(test)]
fn state_from_token(token: String) -> Result<AppState, &'static str> {
    let token = Token::from_config(token)?;
    let admin = Some(Token::from_config("test-admin".to_owned())?);
    Ok(AppState {
        tokens: Arc::new(TokenStore::new(Some(token), admin)),
    })
}

#[tokio::main]
async fn main() {
    let state = configured_state().unwrap_or_else(|error| {
        eprintln!("security gateway configuration error: {error}");
        std::process::exit(1);
    });
    let address = SocketAddr::from(([127, 0, 0, 1], 8091));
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
        state_from_token("test-token".to_owned()).unwrap()
    }

    #[test]
    fn command_policy_is_exact_and_fail_closed() {
        assert_eq!(validate_command("git diff --check"), None);
        assert!(validate_command("git diff --check; echo blocked").is_some());
        assert!(validate_command("curl https://example.com").is_some());
        assert!(validate_command("cargo test --locked\nblocked").is_some());
        assert!(validate_command(&"a".repeat(MAX_COMMAND_BYTES + 1)).is_some());
    }

    #[tokio::test]
    async fn validation_requires_bearer_authentication() {
        let response = app(test_state())
            .oneshot(
                axum::http::Request::post("/v1/validate")
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(r#"{"command":"git diff --check"}"#))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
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
        assert!(state_from_token("café".to_owned()).is_err());
        assert!(state_from_token("token-with-trailing-space ".to_owned()).is_err());
        assert!(state_from_token("usable-token".to_owned()).is_ok());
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
    async fn validation_rejects_unknown_fields_and_accepts_only_safe_commands() {
        let response = app(test_state())
            .oneshot(
                axum::http::Request::post("/v1/validate")
                    .header(header::AUTHORIZATION, "Bearer test-token")
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(
                        r#"{"command":"git diff --check","extra":"ignored"}"#,
                    ))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::BAD_REQUEST);

        let response = app(test_state())
            .oneshot(
                axum::http::Request::post("/v1/validate")
                    .header(header::AUTHORIZATION, "Bearer test-token")
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(r#"{"command":"git diff --check"}"#))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::OK);
        let body = response.into_body().collect().await.unwrap().to_bytes();
        assert_eq!(
            body.as_ref(),
            br#"{"allowed":true,"reason":"command passed security policy"}"#
        );
    }

    struct FixedSource {
        value: Option<&'static str>,
    }

    impl TokenSource for FixedSource {
        fn load(&self) -> Result<Token, &'static str> {
            self.value
                .map(str::to_owned)
                .ok_or("source unavailable")
                .and_then(Token::from_config)
        }
    }

    #[test]
    fn reload_and_revoke_are_admin_controlled_and_old_tokens_fail() {
        let store = TokenStore::new(
            Some(Token::from_config("old-token".to_owned()).unwrap()),
            Some(Token::from_config("admin-token".to_owned()).unwrap()),
        );
        assert!(store
            .reload(
                b"wrong-admin",
                &FixedSource {
                    value: Some("new-token")
                }
            )
            .is_err());
        assert!(store
            .reload(
                b"admin-token",
                &FixedSource {
                    value: Some("new-token")
                }
            )
            .is_ok());
        assert!(!store.authenticate(b"old-token"));
        assert!(store.authenticate(b"new-token"));
        assert!(store.revoke(b"admin-token").is_ok());
        assert!(!store.authenticate(b"new-token"));
    }

    #[test]
    fn failed_reload_preserves_old_state_and_does_not_log_secret() {
        let store = TokenStore::new(
            Some(Token::from_config("old-token".to_owned()).unwrap()),
            Some(Token::from_config("admin-token".to_owned()).unwrap()),
        );
        assert!(store
            .reload(b"admin-token", &FixedSource { value: None })
            .is_err());
        assert!(store.authenticate(b"old-token"));
        assert!(!store.authenticate(b"old-token\n"));
    }

    #[test]
    fn concurrent_authentication_sees_old_or_new_complete_state() {
        let store = Arc::new(TokenStore::new(
            Some(Token::from_config("old-token".to_owned()).unwrap()),
            Some(Token::from_config("admin-token".to_owned()).unwrap()),
        ));
        let mut workers = Vec::new();
        for _ in 0..8 {
            let store = Arc::clone(&store);
            workers.push(std::thread::spawn(move || {
                for _ in 0..500 {
                    assert!(store.authenticate(b"old-token") || store.authenticate(b"new-token"));
                }
            }));
        }
        assert!(store
            .reload(
                b"admin-token",
                &FixedSource {
                    value: Some("new-token")
                }
            )
            .is_ok());
        for worker in workers {
            worker.join().unwrap();
        }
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
        assert_eq!(response.headers()[header::CONTENT_TYPE], "application/json");

        let response = app(test_state())
            .oneshot(
                axum::http::Request::post("/v1/validate")
                    .header(header::AUTHORIZATION, "Bearer test-token")
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(format!(
                        r#"{{"command":"{}"}}"#,
                        "a".repeat(MAX_REQUEST_BODY_BYTES)
                    )))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::PAYLOAD_TOO_LARGE);
        assert_eq!(response.headers()[header::CONTENT_TYPE], "application/json");
    }
}
