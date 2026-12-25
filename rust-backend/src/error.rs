use axum::http::StatusCode;
use serde_json::{Map, Value};

/// Response error codes matching `internal/server/resp/error.go`.
pub const ERR_BAD_REQUEST: &str = "Invalid request parameters";
pub const ERR_INVALID_JSON: &str = "Invalid JSON format";
pub const ERR_INVALID_PARAM: &str = "Invalid parameter";
pub const ERR_VALIDATION: &str = "Input validation failed";
pub const ERR_DUPLICATE_RESOURCE: &str = "Resource already exists";
pub const ERR_RESOURCE_NOT_FOUND: &str = "Resource not found";
pub const ERR_INTERNAL_SERVER: &str = "An unexpected error occurred";
pub const ERR_DATABASE: &str = "Database operation failed";
pub const ERR_UNAUTHORIZED: &str = "Authentication failed";
pub const ERR_TOO_MANY_REQUESTS: &str =
    "Too many failed authentication attempts. Please try again later.";

/// Application error used across handlers and operations.
#[derive(Debug, Clone)]
pub struct AppError {
    pub status: u16,
    pub error_code: Option<String>,
    pub message: String,
    pub params: Option<Map<String, Value>>,
}

impl AppError {
    pub fn new(status: u16, message: impl Into<String>) -> Self {
        Self {
            status,
            error_code: None,
            message: message.into(),
            params: None,
        }
    }

    pub fn bad_request(message: impl Into<String>) -> Self {
        Self::new(400, message)
    }

    pub fn invalid_json() -> Self {
        Self::new(400, ERR_INVALID_JSON)
    }

    pub fn invalid_param() -> Self {
        Self::new(400, ERR_INVALID_PARAM)
    }

    pub fn unauthorized(message: impl Into<String>) -> Self {
        Self::new(401, message)
    }

    pub fn not_found(message: impl Into<String>) -> Self {
        Self::new(404, message)
    }

    pub fn internal(message: impl Into<String>) -> Self {
        Self::new(500, message)
    }

    pub fn with_code(mut self, code: impl Into<String>) -> Self {
        self.error_code = Some(code.into());
        self
    }

    pub fn with_param(mut self, key: impl Into<String>, value: Value) -> Self {
        self.params
            .get_or_insert_with(Map::new)
            .insert(key.into(), value);
        self
    }

    /// Build the response body matching `resp.Error` (code/message).
    pub fn simple_body(&self) -> Value {
        serde_json::json!({ "code": self.status, "message": self.message })
    }

    /// Build the response body matching `resp.ErrorWithAppError`
    /// (code/error_code?/message/params?).
    pub fn app_error_body(&self) -> Value {
        let mut map = Map::new();
        map.insert("code".into(), Value::from(self.status));
        if let Some(code) = &self.error_code {
            map.insert("error_code".into(), Value::from(code.clone()));
        }
        map.insert("message".into(), Value::from(self.message.clone()));
        if let Some(params) = &self.params {
            map.insert("params".into(), Value::Object(params.clone()));
        }
        Value::Object(map)
    }

    pub fn status_code(&self) -> StatusCode {
        StatusCode::from_u16(self.status).unwrap_or(StatusCode::INTERNAL_SERVER_ERROR)
    }
}

impl std::fmt::Display for AppError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}", self.message)
    }
}

impl std::error::Error for AppError {}

impl From<sqlx::Error> for AppError {
    fn from(err: sqlx::Error) -> Self {
        AppError::internal(err.to_string())
    }
}

impl From<String> for AppError {
    fn from(s: String) -> Self {
        AppError::internal(s)
    }
}

impl From<&str> for AppError {
    fn from(s: &str) -> Self {
        AppError::internal(s.to_string())
    }
}
