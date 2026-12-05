use axum::{
    extract::{rejection::JsonRejection, DefaultBodyLimit, Json, State},
    http::{header, HeaderMap, StatusCode},
    response::{IntoResponse, Response},
    routing::{get, post},
    Router,
};
use serde::{Deserialize, Serialize};
use std::{env, net::SocketAddr, sync::Arc, time::Duration};
use subtle::ConstantTimeEq;
use tower_http::{limit::RequestBodyLimitLayer, timeout::TimeoutLayer};

const MAX_REQUEST_BODY_BYTES: usize = 16 * 1024;
const MAX_COMMAND_BYTES: usize = 4 * 1024;
const REQUEST_TIMEOUT: Duration = Duration::from_secs(5);
const AUTH_ENV: &str = "VERIFORGE_SECURITY_TOKEN";

#[derive(Clone)]
struct AppState {
    token: Arc<str>,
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
    let Json(request) = json.map_err(|_| ApiError::InvalidRequest)?;
    let reason = validate_command(&request.command);
    Ok(Json(ValidateResponse {
        allowed: reason.is_none(),
        reason: reason.unwrap_or("command passed security policy"),
    }))
}

fn authenticate(headers: &HeaderMap, state: &AppState) -> Result<(), ApiError> {
    let Some(value) = headers.get(header::AUTHORIZATION) else {
        return Err(ApiError::Unauthorized);
    };
    let Ok(value) = value.to_str() else {
        return Err(ApiError::Unauthorized);
    };
    let Some(provided) = value.strip_prefix("Bearer ") else {
        return Err(ApiError::Unauthorized);
    };
    if provided.is_empty()
        || provided
            .as_bytes()
            .ct_eq(state.token.as_bytes())
            .unwrap_u8()
            != 1
    {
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
        .with_state(state)
}

fn configured_state() -> Result<AppState, &'static str> {
    let token =
        env::var(AUTH_ENV).map_err(|_| "required authentication configuration is missing")?;
    if token.is_empty() || token.len() > 512 || token.chars().any(char::is_control) {
        return Err("authentication configuration is invalid");
    }
    Ok(AppState {
        token: Arc::from(token),
    })
}

#[tokio::main]
async fn main() {
    let state = configured_state().unwrap_or_else(|error| {
        eprintln!("security gateway configuration error: {error}");
        std::process::exit(1);
    });
    let address = SocketAddr::from(([0, 0, 0, 0], 8091));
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
        AppState {
            token: Arc::from("test-token"),
        }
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
                    .body(Body::from(format!(
                        r#"{{"command":"{}"}}"#,
                        "a".repeat(MAX_REQUEST_BODY_BYTES)
                    )))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    }
}
