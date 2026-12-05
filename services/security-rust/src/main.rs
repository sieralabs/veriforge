use axum::{
    extract::Json,
    routing::{get, post},
    Router,
};
use serde::{Deserialize, Serialize};
use std::net::SocketAddr;

#[derive(Serialize)]
struct Health {
    service: &'static str,
    status: &'static str,
}

#[derive(Deserialize)]
struct ValidateRequest {
    command: String,
}

#[derive(Serialize)]
struct ValidateResponse {
    allowed: bool,
    reason: &'static str,
}

async fn health() -> Json<Health> {
    Json(Health {
        service: "security-rust",
        status: "ok",
    })
}

async fn validate(Json(request): Json<ValidateRequest>) -> Json<ValidateResponse> {
    let allowed = !request.command.contains("rm -rf") && !request.command.contains("curl ");
    Json(ValidateResponse {
        allowed,
        reason: if allowed {
            "command passed initial policy"
        } else {
            "command rejected by baseline policy"
        },
    })
}

#[tokio::main]
async fn main() {
    let app = Router::new()
        .route("/healthz", get(health))
        .route("/v1/validate", post(validate));
    let address = SocketAddr::from(([0, 0, 0, 0], 8091));
    println!("veriforge security gateway listening on {address}");
    let listener = tokio::net::TcpListener::bind(address)
        .await
        .expect("bind security gateway");
    axum::serve(listener, app)
        .await
        .expect("serve security gateway");
}
