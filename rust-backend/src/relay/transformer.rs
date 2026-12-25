//! Protocol conversion between OpenAI Chat Completions, OpenAI Responses and
//! Anthropic Messages (client protocol ↔ upstream protocol), including SSE
//! stream event conversion and usage aggregation.

use serde_json::{json, Map, Value};

use crate::relay::state::LlmUsage;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Protocol {
    OpenAIChat,
    OpenAIResponse,
    Anthropic,
}

impl Protocol {
    pub fn from_bit(bit: i32) -> Option<Protocol> {
        match bit {
            x if x == crate::db::models::PROTOCOL_OPENAI_CHAT_COMPLETION as i32 => Some(Protocol::OpenAIChat),
            x if x == crate::db::models::PROTOCOL_OPENAI_RESPONSE as i32 => Some(Protocol::OpenAIResponse),
            x if x == crate::db::models::PROTOCOL_ANTHROPIC_MESSAGE as i32 => Some(Protocol::Anthropic),
            _ => None,
        }
    }

    pub fn bit(self) -> i32 {
        match self {
            Protocol::OpenAIChat => crate::db::models::PROTOCOL_OPENAI_CHAT_COMPLETION as i32,
            Protocol::OpenAIResponse => crate::db::models::PROTOCOL_OPENAI_RESPONSE as i32,
            Protocol::Anthropic => crate::db::models::PROTOCOL_ANTHROPIC_MESSAGE as i32,
        }
    }

    pub fn endpoint_path(self, channel: &crate::db::models::ChannelConfig) -> &str {
        match self {
            Protocol::OpenAIChat => &channel.openai_chat_completion_path,
            Protocol::OpenAIResponse => &channel.openai_response_path,
            Protocol::Anthropic => &channel.anthropic_message_path,
        }
    }

    pub fn error_type(self) -> &'static str {
        match self {
            Protocol::Anthropic => "error",
            _ => "upstream_error",
        }
    }
}

/// Build the full upstream URL for a protocol.
pub fn build_upstream_url(
    channel: &crate::db::models::ChannelConfig,
    protocol: Protocol,
) -> String {
    let base = channel.base_url.trim_end_matches('/');
    let path = protocol.endpoint_path(channel).trim();
    if path.is_empty() {
        base.to_string()
    } else if path.starts_with("http://") || path.starts_with("https://") {
        path.to_string()
    } else if path.starts_with('/') {
        format!("{base}{path}")
    } else {
        format!("{base}/{path}")
    }
}

fn as_str(v: &Value) -> String {
    match v {
        Value::String(s) => s.clone(),
        Value::Null => String::new(),
        other => other.to_string(),
    }
}

fn content_to_text(content: &Value) -> String {
    match content {
        Value::String(s) => s.clone(),
        Value::Array(parts) => parts
            .iter()
            .filter_map(|p| {
                if let Some(t) = p.get("text").and_then(|t| t.as_str()) {
                    Some(t.to_string())
                } else if p.get("type").and_then(|t| t.as_str()) == Some("image_url") {
                    let url = p
                        .get("image_url")
                        .and_then(|u| u.get("url").or(Some(u)))
                        .and_then(|u| u.as_str())
                        .unwrap_or("");
                    Some(format!("![image]({url})"))
                } else {
                    None
                }
            })
            .collect::<Vec<_>>()
            .join("\n"),
        _ => String::new(),
    }
}

fn web_search_result_text(block: &Value) -> String {
    let content = block.get("content").unwrap_or(&Value::Null);
    match content {
        Value::Array(items) => {
            let mut lines = Vec::new();
            for item in items {
                let ty = item.get("type").and_then(Value::as_str).unwrap_or("");
                if ty == "web_search_tool_result_error" {
                    let code = item
                        .get("error_code")
                        .and_then(Value::as_str)
                        .unwrap_or("search_error");
                    lines.push(format!("Web search error: {code}"));
                    continue;
                }
                let title = item.get("title").and_then(Value::as_str).unwrap_or("");
                let url = item.get("url").and_then(Value::as_str).unwrap_or("");
                if title.is_empty() && url.is_empty() {
                    continue;
                }
                if title.is_empty() {
                    lines.push(url.to_string());
                } else if url.is_empty() {
                    lines.push(title.to_string());
                } else {
                    lines.push(format!("{title} ({url})"));
                }
            }
            if lines.is_empty() {
                "Web search returned no results.".to_string()
            } else {
                format!("Web search results:\n{}", lines.join("\n"))
            }
        }
        Value::Object(map) => {
            if map.get("type").and_then(Value::as_str) == Some("web_search_tool_result_error") {
                let code = map
                    .get("error_code")
                    .and_then(Value::as_str)
                    .unwrap_or("search_error");
                format!("Web search error: {code}")
            } else {
                map.get("text")
                    .and_then(Value::as_str)
                    .unwrap_or("Web search completed.")
                    .to_string()
            }
        }
        Value::String(text) => text.clone(),
        _ => "Web search completed.".to_string(),
    }
}

/// Convert OpenAI content (string or content parts) to Anthropic content blocks.
fn openai_content_to_anthropic(content: &Value) -> Value {
    match content {
        Value::String(s) => json!([{ "type": "text", "text": s }]),
        Value::Array(parts) => {
            let mut blocks = Vec::new();
            for p in parts {
                let ty = p.get("type").and_then(|t| t.as_str()).unwrap_or("text");
                match ty {
                    "text" => blocks.push(json!({"type":"text","text": p.get("text").and_then(|t| t.as_str()).unwrap_or("")})),
                    "image_url" => {
                        let url = p
                            .get("image_url")
                            .and_then(|u| u.get("url").or(Some(u)).and_then(|x| x.as_str()))
                            .unwrap_or("");
                        if let Some(rest) = url.strip_prefix("data:") {
                            let mut parts = rest.splitn(2, ';');
                            let media_type = parts.next().unwrap_or("image/png");
                            let data_part = parts.next().unwrap_or("");
                            let data = data_part.strip_prefix("base64,").unwrap_or(data_part);
                            blocks.push(json!({
                                "type": "image",
                                "source": {"type": "base64", "media_type": media_type, "data": data}
                            }));
                        } else if !url.is_empty() {
                            blocks.push(json!({
                                "type": "image",
                                "source": {"type": "url", "url": url}
                            }));
                        }
                    }
                    _ => {
                        if let Some(t) = p.get("text").and_then(|t| t.as_str()) {
                            blocks.push(json!({"type":"text","text": t}));
                        }
                    }
                }
            }
            if blocks.is_empty() {
                json!([{"type":"text","text":""}])
            } else {
                Value::Array(blocks)
            }
        }
        _ => json!([{"type":"text","text":""}]),
    }
}

fn tool_call_arguments(call: &Value) -> String {
    match call.pointer("/function/arguments") {
        Some(Value::String(s)) => s.clone(),
        Some(v) if !v.is_null() => v.to_string(),
        _ => "{}".to_string(),
    }
}

/// Convert an OpenAI Chat Completions request body to an Anthropic Messages body.
pub fn chat_to_anthropic(body: &Value, model: &str) -> Result<Value, String> {
    let messages = body
        .get("messages")
        .and_then(|m| m.as_array())
        .ok_or_else(|| "messages is required".to_string())?;
    let mut system_parts: Vec<Value> = Vec::new();
    let mut out_messages: Vec<Value> = Vec::new();
    for msg in messages {
        let role = msg.get("role").and_then(|r| r.as_str()).unwrap_or("user");
        match role {
            "system" | "developer" => {
                let text = content_to_text(msg.get("content").unwrap_or(&Value::Null));
                if !text.is_empty() {
                    system_parts.push(json!({"type":"text","text": text}));
                }
            }
            "tool" => {
                let call_id = msg.get("tool_call_id").and_then(|v| v.as_str()).unwrap_or("");
                let text = content_to_text(msg.get("content").unwrap_or(&Value::Null));
                out_messages.push(json!({
                    "role": "user",
                    "content": [{
                        "type": "tool_result",
                        "tool_use_id": call_id,
                        "content": text
                    }]
                }));
            }
            "assistant" => {
                let mut blocks: Vec<Value> = Vec::new();
                if let Some(content) = msg.get("content") {
                    let text = match content {
                        Value::String(s) => s.clone(),
                        Value::Array(_) => content_to_text(content),
                        _ => String::new(),
                    };
                    if !text.is_empty() {
                        blocks.push(json!({"type":"text","text": text}));
                    }
                }
                if let Some(calls) = msg.get("tool_calls").and_then(|c| c.as_array()) {
                    for call in calls {
                        let id = call.get("id").and_then(|v| v.as_str()).unwrap_or("");
                        let name = call.pointer("/function/name").and_then(|v| v.as_str()).unwrap_or("");
                        let args_text = tool_call_arguments(call);
                        let input: Value = serde_json::from_str(&args_text).unwrap_or_else(|_| json!({}));
                        blocks.push(json!({
                            "type": "tool_use",
                            "id": id,
                            "name": name,
                            "input": input
                        }));
                    }
                }
                if blocks.is_empty() {
                    blocks.push(json!({"type":"text","text":""}));
                }
                out_messages.push(json!({"role": "assistant", "content": blocks}));
            }
            _ => {
                let content = msg.get("content").unwrap_or(&Value::Null);
                out_messages.push(json!({
                    "role": "user",
                    "content": openai_content_to_anthropic(content)
                }));
            }
        }
    }
    if out_messages.is_empty() {
        out_messages.push(json!({"role": "user", "content": [{"type":"text","text":""}]}));
    }
    let mut out = Map::new();
    out.insert("model".into(), json!(model));
    out.insert("messages".into(), Value::Array(out_messages));
    if !system_parts.is_empty() {
        out.insert("system".into(), Value::Array(system_parts));
    }
    let max_tokens = body
        .get("max_completion_tokens")
        .or_else(|| body.get("max_tokens"))
        .and_then(|v| v.as_i64())
        .unwrap_or(4096);
    out.insert("max_tokens".into(), json!(max_tokens));
    for key in ["temperature", "top_p"] {
        if let Some(v) = body.get(key) {
            if !v.is_null() {
                out.insert(key.into(), v.clone());
            }
        }
    }
    if let Some(stop) = body.get("stop") {
        let stops: Vec<String> = match stop {
            Value::String(s) => vec![s.clone()],
            Value::Array(arr) => arr.iter().map(as_str).filter(|s| !s.is_empty()).collect(),
            _ => Vec::new(),
        };
        if !stops.is_empty() {
            out.insert("stop_sequences".into(), json!(stops));
        }
    }
    if let Some(stream) = body.get("stream").and_then(|v| v.as_bool()) {
        out.insert("stream".into(), json!(stream));
    }
    if let Some(tools) = body.get("tools").and_then(|t| t.as_array()) {
        let anth_tools: Vec<Value> = tools
            .iter()
            .filter_map(|t| {
                let func = t.get("function")?;
                Some(json!({
                    "name": func.get("name").and_then(|v| v.as_str()).unwrap_or(""),
                    "description": func.get("description").and_then(|v| v.as_str()).unwrap_or(""),
                    "input_schema": func.get("parameters").cloned().unwrap_or_else(|| json!({"type":"object","properties":{}})),
                }))
            })
            .collect();
        if !anth_tools.is_empty() {
            out.insert("tools".into(), Value::Array(anth_tools));
        }
        if let Some(tc) = body.get("tool_choice") {
            let mapped = match tc {
                Value::String(s) if s == "auto" => json!({"type":"auto"}),
                Value::String(s) if s == "none" => json!({"type":"none"}),
                Value::String(s) if s == "required" => json!({"type":"any"}),
                v => {
                    let name = v.pointer("/function/name").and_then(|x| x.as_str());
                    match name {
                        Some(n) => json!({"type":"tool","name": n}),
                        None => json!({"type":"auto"}),
                    }
                }
            };
            out.insert("tool_choice".into(), mapped);
        }
    }
    if let Some(effort) = extract_reasoning_effort_from_chat(body) {
        if effort == "none" {
            out.insert("thinking".into(), json!({"type":"disabled"}));
        } else {
            let budget = match effort.as_str() {
                "low" => 2048,
                "medium" => 8192,
                "high" => 16384,
                "xhigh" => 24576,
                _ => 8192,
            };
            out.insert("thinking".into(), json!({"type":"enabled","budget_tokens": budget}));
            if let Some(max_tokens) = out.get("max_tokens").and_then(|v| v.as_i64()) {
                if max_tokens <= budget {
                    out.insert("max_tokens".into(), json!(budget + 4096));
                }
            }
        }
    }
    Ok(Value::Object(out))
}

fn extract_reasoning_effort_from_chat(body: &Value) -> Option<String> {
    if let Some(v) = body.get("reasoning_effort").and_then(|v| v.as_str()) {
        return Some(v.trim().to_ascii_lowercase());
    }
    if let Some(v) = body.pointer("/reasoning/effort").and_then(|v| v.as_str()) {
        return Some(v.trim().to_ascii_lowercase());
    }
    if let Some(v) = body.pointer("/output_config/effort").and_then(|v| v.as_str()) {
        return Some(v.trim().to_ascii_lowercase());
    }
    None
}

fn anthropic_tool_choice_to_openai(tc: &Value) -> Value {
    match tc.get("type").and_then(|t| t.as_str()).unwrap_or("auto") {
        "any" => json!("required"),
        "none" => json!("none"),
        "tool" => json!({
            "type": "function",
            "function": {"name": tc.get("name").and_then(|n| n.as_str()).unwrap_or("")}
        }),
        _ => json!("auto"),
    }
}

/// Convert an Anthropic Messages body to an OpenAI Chat body.
pub fn anthropic_to_chat(body: &Value, model: &str, streaming: bool) -> Result<Value, String> {
    let messages = body
        .get("messages")
        .and_then(|m| m.as_array())
        .ok_or_else(|| "messages is required".to_string())?;
    let mut out_messages: Vec<Value> = Vec::new();
    if let Some(system) = body.get("system") {
        let text = match system {
            Value::String(s) => s.clone(),
            Value::Array(blocks) => blocks
                .iter()
                .filter_map(|b| b.get("text").and_then(|t| t.as_str()))
                .collect::<Vec<_>>()
                .join("\n"),
            _ => String::new(),
        };
        if !text.is_empty() {
            out_messages.push(json!({"role": "system", "content": text}));
        }
    }
    for msg in messages {
        let role = msg.get("role").and_then(|r| r.as_str()).unwrap_or("user");
        let content = msg.get("content").unwrap_or(&Value::Null);
        if let Value::Array(blocks) = content {
            let mut text_parts = Vec::new();
            let mut tool_calls = Vec::new();
            let mut tool_results: Vec<Value> = Vec::new();
            for b in blocks {
                match b.get("type").and_then(|t| t.as_str()).unwrap_or("") {
                    "tool_result" => {
                        let id = b.get("tool_use_id").and_then(|v| v.as_str()).unwrap_or("");
                        let result_content = b.get("content").cloned().unwrap_or(Value::Null);
                        tool_results.push(json!({
                            "role": "tool",
                            "tool_call_id": id,
                            "content": content_to_text(&result_content)
                        }));
                    }
                    "web_search_tool_result" | "web_search_tool_result_error" => {
                        let id = b.get("tool_use_id").and_then(|v| v.as_str()).unwrap_or("");
                        tool_results.push(json!({
                            "role": "tool",
                            "tool_call_id": id,
                            "content": web_search_result_text(b)
                        }));
                    }
                    "tool_use" | "server_tool_use" => {
                        let id = b.get("id").and_then(|v| v.as_str()).unwrap_or("");
                        let name = b.get("name").and_then(|v| v.as_str()).unwrap_or("");
                        let input = b.get("input").cloned().unwrap_or_else(|| json!({}));
                        tool_calls.push(json!({
                            "id": id,
                            "type": "function",
                            "function": {"name": name, "arguments": serde_json::to_string(&input).unwrap_or_else(|_| "{}".into())}
                        }));
                    }
                    "text" => {
                        if let Some(t) = b.get("text").and_then(|t| t.as_str()) {
                            text_parts.push(t.to_string());
                        }
                    }
                    _ => {}
                }
            }
            let text = text_parts.join("");
            if !tool_results.is_empty() {
                if role == "assistant" && !tool_calls.is_empty() {
                    out_messages.push(json!({
                        "role": "assistant",
                        "content": if text.is_empty() { Value::Null } else { Value::String(text) },
                        "tool_calls": tool_calls
                    }));
                } else if role == "assistant" && !text.is_empty() {
                    out_messages.push(json!({"role": "assistant", "content": text}));
                }
                out_messages.extend(tool_results);
                continue;
            }
            if role == "assistant" {
                if !tool_calls.is_empty() {
                    out_messages.push(json!({
                        "role": "assistant",
                        "content": if text.is_empty() { Value::Null } else { Value::String(text) },
                        "tool_calls": tool_calls
                    }));
                } else {
                    out_messages.push(json!({"role": "assistant", "content": text}));
                }
            } else {
                out_messages.push(json!({"role": "user", "content": text}));
            }
        } else {
            out_messages.push(json!({"role": role, "content": content}));
        }
    }
    let mut out = Map::new();
    out.insert("model".into(), json!(model));
    out.insert("messages".into(), Value::Array(out_messages));
    if let Some(mt) = body.get("max_tokens").and_then(|v| v.as_i64()) {
        out.insert("max_tokens".into(), json!(mt));
    }
    for key in ["temperature", "top_p"] {
        if let Some(v) = body.get(key) {
            if !v.is_null() {
                out.insert(key.into(), v.clone());
            }
        }
    }
    if let Some(stops) = body.get("stop_sequences").and_then(|v| v.as_array()) {
        let arr: Vec<Value> = stops.clone();
        if !arr.is_empty() {
            out.insert("stop".into(), Value::Array(arr));
        }
    }
    if streaming {
        out.insert("stream".into(), json!(true));
        out.insert("stream_options".into(), json!({"include_usage": true}));
    }
    if let Some(tools) = body.get("tools").and_then(|t| t.as_array()) {
        let chat_tools: Vec<Value> = tools
            .iter()
            .map(|t| {
                json!({
                    "type": "function",
                    "function": {
                        "name": t.get("name").and_then(|v| v.as_str()).unwrap_or(""),
                        "description": t.get("description").and_then(|v| v.as_str()).unwrap_or(""),
                        "parameters": t.get("input_schema").cloned().unwrap_or_else(|| json!({"type":"object","properties":{}})),
                    }
                })
            })
            .collect();
        if !chat_tools.is_empty() {
            out.insert("tools".into(), Value::Array(chat_tools));
        }
        if let Some(tc) = body.get("tool_choice") {
            out.insert("tool_choice".into(), anthropic_tool_choice_to_openai(tc));
        }
    }
    // Thinking level mapping.
    let effort = extract_effective_reasoning_effort(body);
    if !effort.is_empty() {
        if body.get("thinking").is_some() {
            out.insert("reasoning_effort".into(), json!(effort));
        } else if let Some(oc) = body.get("output_config").and_then(|o| o.get("effort")) {
            if !oc.is_null() {
                out.insert("reasoning_effort".into(), json!(effort));
            }
        }
    }
    Ok(Value::Object(out))
}

/// Extract effective reasoning effort from an outbound request body
/// (mirrors Go `internal/relay/reasoning.go`).
pub fn extract_effective_reasoning_effort(body: &Value) -> String {
    if !body.is_object() {
        return String::new();
    }
    if let Some(e) = body.pointer("/output_config/effort").and_then(|v| v.as_str()) {
        let n = e.trim().to_ascii_lowercase();
        if !n.is_empty() {
            return n;
        }
    }
    if let Some(e) = body.pointer("/reasoning/effort").and_then(|v| v.as_str()) {
        let n = e.trim().to_ascii_lowercase();
        if !n.is_empty() {
            return n;
        }
    }
    if let Some(e) = body.get("reasoning_effort").and_then(|v| v.as_str()) {
        let n = e.trim().to_ascii_lowercase();
        if !n.is_empty() {
            return n;
        }
    }
    if let Some(thinking) = body.get("thinking").filter(|t| t.is_object()) {
        let ty = thinking.get("type").and_then(|v| v.as_str()).unwrap_or("").trim().to_ascii_lowercase();
        return match ty.as_str() {
            "disabled" | "between_tools" => "none".into(),
            "adaptive" => "high".into(),
            "enabled" => {
                if let Some(tokens) = thinking.get("budget_tokens").and_then(|v| v.as_i64()) {
                    if tokens > 0 {
                        if tokens <= 5000 {
                            "low".into()
                        } else if tokens <= 15000 {
                            "medium".into()
                        } else if tokens <= 30000 {
                            "high".into()
                        } else {
                            "xhigh".into()
                        }
                    } else {
                        "medium".into()
                    }
                } else {
                    "medium".into()
                }
            }
            _ => String::new(),
        };
    }
    String::new()
}

/// Extract client reasoning effort from an inbound request body (per protocol).
pub fn extract_client_reasoning_effort(protocol: Protocol, body: &Value) -> String {
    let _ = protocol;
    extract_effective_reasoning_effort(body)
}

// ---------------------------------------------------------------------------
// Responses (OpenAI) conversions
// ---------------------------------------------------------------------------

fn responses_input_to_messages(body: &Value) -> (Vec<Value>, String) {
    let mut messages = Vec::new();
    let mut system_text = body
        .get("instructions")
        .and_then(|v| v.as_str())
        .unwrap_or("")
        .to_string();
    match body.get("input") {
        Some(Value::String(s)) => {
            messages.push(json!({"role":"user","content": s}));
        }
        Some(Value::Array(items)) => {
            for item in items {
                let ty = item.get("type").and_then(|t| t.as_str()).unwrap_or("message");
                if ty == "message" || item.get("role").is_some() {
                    let role = item.get("role").and_then(|r| r.as_str()).unwrap_or("user");
                    let content = item.get("content").cloned().unwrap_or(Value::Null);
                    let text = if let Some(arr) = content.as_array() {
                        arr.iter()
                            .filter_map(|p| p.get("text").and_then(|t| t.as_str()).map(|s| s.to_string()))
                            .collect::<Vec<_>>()
                            .join("")
                    } else {
                        as_str(&content)
                    };
                    if role == "system" || role == "developer" {
                        if !system_text.is_empty() {
                            system_text.push('\n');
                        }
                        system_text.push_str(&text);
                    } else {
                        messages.push(json!({"role": role, "content": text}));
                    }
                } else if ty == "function_call" {
                    let call_id = item.get("call_id").and_then(|v| v.as_str()).unwrap_or("");
                    let name = item.get("name").and_then(|v| v.as_str()).unwrap_or("");
                    let args = item.get("arguments").and_then(|v| v.as_str()).unwrap_or("{}");
                    messages.push(json!({
                        "role": "assistant",
                        "content": Value::Null,
                        "tool_calls": [{
                            "id": call_id,
                            "type": "function",
                            "function": {"name": name, "arguments": args}
                        }]
                    }));
                } else if ty == "function_call_output" {
                    let call_id = item.get("call_id").and_then(|v| v.as_str()).unwrap_or("");
                    let output = item.get("output").map(as_str).unwrap_or_default();
                    messages.push(json!({
                        "role": "tool",
                        "tool_call_id": call_id,
                        "content": output
                    }));
                }
            }
        }
        _ => {}
    }
    (messages, system_text)
}

/// Convert a Responses API request body to a Chat Completions body.
pub fn responses_to_chat(body: &Value, model: &str, streaming: bool) -> Value {
    let (messages, system_text) = responses_input_to_messages(body);
    let mut out_messages: Vec<Value> = Vec::new();
    if !system_text.is_empty() {
        out_messages.push(json!({"role": "system", "content": system_text}));
    }
    out_messages.extend(messages);
    if out_messages.is_empty() {
        out_messages.push(json!({"role": "user", "content": ""}));
    }
    let mut out = Map::new();
    out.insert("model".into(), json!(model));
    out.insert("messages".into(), Value::Array(out_messages));
    if let Some(mt) = body.get("max_output_tokens").and_then(|v| v.as_i64()) {
        out.insert("max_tokens".into(), json!(mt));
    }
    for key in ["temperature", "top_p"] {
        if let Some(v) = body.get(key) {
            if !v.is_null() {
                out.insert(key.into(), v.clone());
            }
        }
    }
    if streaming {
        out.insert("stream".into(), json!(true));
        out.insert("stream_options".into(), json!({"include_usage": true}));
    }
    if let Some(tools) = body.get("tools").and_then(|t| t.as_array()) {
        let chat_tools: Vec<Value> = tools
            .iter()
            .filter_map(|t| {
                let name = t.get("name").and_then(|v| v.as_str());
                let params = t.get("parameters");
                name.map(|n| {
                    json!({
                        "type": "function",
                        "function": {
                            "name": n,
                            "description": t.get("description").and_then(|v| v.as_str()).unwrap_or(""),
                            "parameters": params.cloned().unwrap_or_else(|| json!({"type":"object","properties":{}})),
                        }
                    })
                })
            })
            .collect();
        if !chat_tools.is_empty() {
            out.insert("tools".into(), Value::Array(chat_tools));
        }
        if let Some(tc) = body.get("tool_choice") {
            let mapped = match tc {
                Value::String(s) => json!(s),
                v => {
                    let name = v.get("name").and_then(|x| x.as_str()).or_else(|| v.pointer("/function/name").and_then(|x| x.as_str()));
                    match name {
                        Some(n) => json!({"type":"function","function":{"name": n}}),
                        None => json!("auto"),
                    }
                }
            };
            out.insert("tool_choice".into(), mapped);
        }
    }
    let effort = extract_effective_reasoning_effort(body);
    if !effort.is_empty() {
        out.insert("reasoning_effort".into(), json!(effort));
    }
    Value::Object(out)
}

/// Convert a Chat Completions request body to a Responses API body.
pub fn chat_to_responses(body: &Value, model: &str, streaming: bool) -> Result<Value, String> {
    let messages = body
        .get("messages")
        .and_then(|m| m.as_array())
        .ok_or_else(|| "messages is required".to_string())?;
    let mut instructions = Vec::new();
    let mut input: Vec<Value> = Vec::new();
    for msg in messages {
        let role = msg.get("role").and_then(|r| r.as_str()).unwrap_or("user");
        let text = content_to_text(msg.get("content").unwrap_or(&Value::Null));
        match role {
            "system" | "developer" => instructions.push(text),
            "tool" => {
                let call_id = msg.get("tool_call_id").and_then(|v| v.as_str()).unwrap_or("");
                input.push(json!({
                    "type": "function_call_output",
                    "call_id": call_id,
                    "output": text
                }));
            }
            "assistant" => {
                if !text.is_empty() {
                    input.push(json!({"role": "assistant", "content": text}));
                }
                if let Some(calls) = msg.get("tool_calls").and_then(|c| c.as_array()) {
                    for call in calls {
                        input.push(json!({
                            "type": "function_call",
                            "call_id": call.get("id").and_then(|v| v.as_str()).unwrap_or(""),
                            "name": call.pointer("/function/name").and_then(|v| v.as_str()).unwrap_or(""),
                            "arguments": tool_call_arguments(call),
                        }));
                    }
                }
            }
            _ => input.push(json!({"role": "user", "content": text})),
        }
    }
    if input.is_empty() {
        input.push(json!({"role": "user", "content": ""}));
    }
    let mut out = Map::new();
    out.insert("model".into(), json!(model));
    out.insert("input".into(), Value::Array(input));
    if !instructions.is_empty() {
        out.insert("instructions".into(), json!(instructions.join("\n")));
    }
    if let Some(mt) = body
        .get("max_completion_tokens")
        .or_else(|| body.get("max_tokens"))
        .and_then(|v| v.as_i64())
    {
        out.insert("max_output_tokens".into(), json!(mt));
    }
    for key in ["temperature", "top_p"] {
        if let Some(v) = body.get(key) {
            if !v.is_null() {
                out.insert(key.into(), v.clone());
            }
        }
    }
    if streaming {
        out.insert("stream".into(), json!(true));
    }
    if let Some(tools) = body.get("tools").and_then(|t| t.as_array()) {
        let resp_tools: Vec<Value> = tools
            .iter()
            .filter_map(|t| {
                let func = t.get("function")?;
                Some(json!({
                    "type": "function",
                    "name": func.get("name").and_then(|v| v.as_str()).unwrap_or(""),
                    "description": func.get("description").and_then(|v| v.as_str()).unwrap_or(""),
                    "parameters": func.get("parameters").cloned().unwrap_or_else(|| json!({"type":"object","properties":{}})),
                }))
            })
            .collect();
        if !resp_tools.is_empty() {
            out.insert("tools".into(), Value::Array(resp_tools));
        }
        if let Some(tc) = body.get("tool_choice") {
            let mapped = match tc {
                Value::String(s) => json!(s),
                v => {
                    let name = v.pointer("/function/name").and_then(|x| x.as_str());
                    match name {
                        Some(n) => json!({"type":"function","name": n}),
                        None => json!("auto"),
                    }
                }
            };
            out.insert("tool_choice".into(), mapped);
        }
    }
    let effort = extract_effective_reasoning_effort(body);
    if !effort.is_empty() && effort != "none" {
        out.insert("reasoning".into(), json!({"effort": effort}));
    }
    Ok(Value::Object(out))
}

/// Convert a Responses request body to Anthropic Messages body.
pub fn responses_to_anthropic(body: &Value, model: &str) -> Result<Value, String> {
    let chat = responses_to_chat(body, model, false);
    chat_to_anthropic(&chat, model)
}

/// Convert an Anthropic body to Responses body.
pub fn anthropic_to_responses(body: &Value, model: &str, streaming: bool) -> Result<Value, String> {
    let chat = anthropic_to_chat(body, model, false)?;
    chat_to_responses(&chat, model, streaming)
}

/// Convert an inbound request body from client protocol to upstream protocol.
pub fn convert_request(
    client: Protocol,
    upstream: Protocol,
    body: &Value,
    upstream_model: &str,
    streaming: bool,
) -> Result<Value, String> {
    if client == upstream {
        let mut out = body.clone();
        if let Some(obj) = out.as_object_mut() {
            obj.insert("model".into(), json!(upstream_model));
        }
        return Ok(out);
    }
    let converted = match (client, upstream) {
        (Protocol::OpenAIChat, Protocol::Anthropic) => chat_to_anthropic(body, upstream_model)?,
        (Protocol::OpenAIChat, Protocol::OpenAIResponse) => chat_to_responses(body, upstream_model, streaming)?,
        (Protocol::Anthropic, Protocol::OpenAIChat) => anthropic_to_chat(body, upstream_model, streaming)?,
        (Protocol::Anthropic, Protocol::OpenAIResponse) => anthropic_to_responses(body, upstream_model, streaming)?,
        (Protocol::OpenAIResponse, Protocol::OpenAIChat) => {
            let mut out = responses_to_chat(body, upstream_model, streaming);
            if streaming {
                if let Some(obj) = out.as_object_mut() {
                    obj.insert("stream".into(), json!(true));
                    obj.insert("stream_options".into(), json!({"include_usage": true}));
                }
            }
            out
        }
        (Protocol::OpenAIResponse, Protocol::Anthropic) => responses_to_anthropic(body, upstream_model)?,
        _ => body.clone(),
    };
    Ok(converted)
}

// ---------------------------------------------------------------------------
// Usage extraction
// ---------------------------------------------------------------------------

pub fn extract_usage_from_json(protocol: Protocol, body: &Value) -> LlmUsage {
    match protocol {
        Protocol::OpenAIChat | Protocol::OpenAIResponse => {
            let usage = body.get("usage").or_else(|| body.pointer("/response/usage"));
            let Some(u) = usage else {
                return LlmUsage::default();
            };
            let prompt = u.get("prompt_tokens").or_else(|| u.get("input_tokens")).and_then(|v| v.as_i64()).unwrap_or(0);
            let completion = u.get("completion_tokens").or_else(|| u.get("output_tokens")).and_then(|v| v.as_i64()).unwrap_or(0);
            let total = u.get("total_tokens").and_then(|v| v.as_i64()).unwrap_or(prompt + completion);
            let cached = u
                .pointer("/prompt_tokens_details/cached_tokens")
                .or_else(|| u.pointer("/input_tokens_details/cached_tokens"))
                .and_then(|v| v.as_i64())
                .unwrap_or(0);
            LlmUsage {
                prompt_tokens: prompt,
                completion_tokens: completion,
                total_tokens: total,
                cached_tokens: cached,
                write_cached_tokens: 0,
            }
        }
        Protocol::Anthropic => {
            let u = body.get("usage").or_else(|| body.pointer("/message/usage"));
            let Some(u) = u else {
                return LlmUsage::default();
            };
            let input = u.get("input_tokens").and_then(|v| v.as_i64()).unwrap_or(0);
            let output = u.get("output_tokens").and_then(|v| v.as_i64()).unwrap_or(0);
            let cache_read = u.get("cache_read_input_tokens").and_then(|v| v.as_i64()).unwrap_or(0);
            let cache_write = u.get("cache_creation_input_tokens").and_then(|v| v.as_i64()).unwrap_or(0);
            LlmUsage {
                prompt_tokens: input + cache_read + cache_write,
                completion_tokens: output,
                total_tokens: input + cache_read + cache_write + output,
                cached_tokens: cache_read,
                write_cached_tokens: cache_write,
            }
        }
    }
}

/// Aggregate final usage from all SSE events of a stream (client protocol frames).
pub fn aggregate_stream_usage(protocol: Protocol, raw_events: &[(Option<String>, String)]) -> LlmUsage {
    let mut usage = LlmUsage::default();
    for (_, data) in raw_events {
        if data.trim() == "[DONE]" {
            continue;
        }
        let Ok(v) = serde_json::from_str::<Value>(data) else {
            continue;
        };
        match protocol {
            Protocol::OpenAIChat => {
                if v.get("usage").map(|u| !u.is_null()).unwrap_or(false) {
                    usage = extract_usage_from_json(Protocol::OpenAIChat, &v);
                }
            }
            Protocol::OpenAIResponse => {
                if v.get("type").and_then(|t| t.as_str()) == Some("response.completed")
                    || v.get("type").and_then(|t| t.as_str()) == Some("response.incomplete")
                {
                    if let Some(resp) = v.get("response") {
                        usage = extract_usage_from_json(Protocol::OpenAIResponse, resp);
                    }
                }
            }
            Protocol::Anthropic => {
                let ty = v.get("type").and_then(|t| t.as_str()).unwrap_or("");
                if ty == "message_start" {
                    if let Some(m) = v.get("message") {
                        usage = extract_usage_from_json(Protocol::Anthropic, m);
                    }
                } else if ty == "message_delta" {
                    if let Some(u) = v.get("usage") {
                        if let Some(out) = u.get("output_tokens").and_then(|x| x.as_i64()) {
                            usage.completion_tokens = out;
                            usage.total_tokens = usage.prompt_tokens + out;
                        }
                        if let Some(inp) = u.get("input_tokens").and_then(|x| x.as_i64()) {
                            usage.prompt_tokens = inp;
                        }
                    }
                }
            }
        }
    }
    usage
}

// ---------------------------------------------------------------------------
// Non-stream response conversion
// ---------------------------------------------------------------------------

fn map_finish_reason(fr: &str) -> &'static str {
    match fr {
        "stop" => "stop",
        "length" => "length",
        "tool_calls" | "function_call" => "tool_calls",
        "content_filter" => "content_filter",
        _ => "stop",
    }
}

fn chat_response_to_anthropic(resp: &Value, model: &str) -> Value {
    let choice = resp.get("choices").and_then(|c| c.as_array()).and_then(|a| a.first()).cloned().unwrap_or(Value::Null);
    let message = choice.get("message").cloned().unwrap_or(Value::Null);
    let mut content = Vec::new();
    if let Some(text) = message.get("content").and_then(|c| c.as_str()) {
        if !text.is_empty() {
            content.push(json!({"type":"text","text": text}));
        }
    }
    if let Some(calls) = message.get("tool_calls").and_then(|c| c.as_array()) {
        for call in calls {
            let args = tool_call_arguments(call);
            content.push(json!({
                "type": "tool_use",
                "id": call.get("id").and_then(|v| v.as_str()).unwrap_or(""),
                "name": call.pointer("/function/name").and_then(|v| v.as_str()).unwrap_or(""),
                "input": serde_json::from_str::<Value>(&args).unwrap_or_else(|_| json!({}))
            }));
        }
    }
    let finish = choice.get("finish_reason").and_then(|v| v.as_str()).unwrap_or("stop");
    let stop_reason = match finish {
        "length" => "max_tokens",
        "tool_calls" | "function_call" => "tool_use",
        _ => "end_turn",
    };
    let usage = extract_usage_from_json(Protocol::OpenAIChat, resp);
    json!({
        "id": resp.get("id").and_then(|v| v.as_str()).unwrap_or("msg_0"),
        "type": "message",
        "role": "assistant",
        "model": model,
        "content": content,
        "stop_reason": stop_reason,
        "stop_sequence": Value::Null,
        "usage": {
            "input_tokens": usage.prompt_tokens.saturating_sub(usage.cached_tokens + usage.write_cached_tokens),
            "output_tokens": usage.completion_tokens,
            "cache_read_input_tokens": usage.cached_tokens,
            "cache_creation_input_tokens": usage.write_cached_tokens,
        }
    })
}

fn anthropic_response_to_chat(resp: &Value, model: &str) -> Value {
    let mut text = String::new();
    let mut tool_calls = Vec::new();
    if let Some(blocks) = resp.get("content").and_then(|c| c.as_array()) {
        for b in blocks {
            match b.get("type").and_then(|t| t.as_str()).unwrap_or("") {
                "text" => {
                    if let Some(t) = b.get("text").and_then(|t| t.as_str()) {
                        text.push_str(t);
                    }
                }
                "tool_use" | "server_tool_use" => {
                    let input = b.get("input").cloned().unwrap_or_else(|| json!({}));
                    tool_calls.push(json!({
                        "id": b.get("id").and_then(|v| v.as_str()).unwrap_or(""),
                        "type": "function",
                        "function": {
                            "name": b.get("name").and_then(|v| v.as_str()).unwrap_or(""),
                            "arguments": serde_json::to_string(&input).unwrap_or_else(|_| "{}".into())
                        }
                    }));
                }
                "web_search_tool_result" | "web_search_tool_result_error" => {
                    let summary = web_search_result_text(b);
                    if !summary.is_empty() {
                        if !text.is_empty() {
                            text.push('\n');
                        }
                        text.push_str(&summary);
                    }
                }
                _ => {}
            }
        }
    }
    let stop_reason = resp.get("stop_reason").and_then(|v| v.as_str()).unwrap_or("end_turn");
    let finish_reason = match stop_reason {
        "max_tokens" => "length",
        "tool_use" => "tool_calls",
        _ => "stop",
    };
    let input_tokens = resp.pointer("/usage/input_tokens").and_then(|v| v.as_i64()).unwrap_or(0);
    let cache_read = resp.pointer("/usage/cache_read_input_tokens").and_then(|v| v.as_i64()).unwrap_or(0);
    let cache_write = resp.pointer("/usage/cache_creation_input_tokens").and_then(|v| v.as_i64()).unwrap_or(0);
    let output_tokens = resp.pointer("/usage/output_tokens").and_then(|v| v.as_i64()).unwrap_or(0);
    let message = if tool_calls.is_empty() {
        json!({"role": "assistant", "content": text})
    } else {
        json!({"role": "assistant", "content": if text.is_empty() { Value::Null } else { Value::String(text) }, "tool_calls": tool_calls})
    };
    json!({
        "id": resp.get("id").and_then(|v| v.as_str()).unwrap_or("chatcmpl-0"),
        "object": "chat.completion",
        "created": chrono::Utc::now().timestamp(),
        "model": model,
        "choices": [{
            "index": 0,
            "message": message,
            "finish_reason": finish_reason
        }],
        "usage": {
            "prompt_tokens": input_tokens + cache_read + cache_write,
            "completion_tokens": output_tokens,
            "total_tokens": input_tokens + cache_read + cache_write + output_tokens,
            "prompt_tokens_details": {"cached_tokens": cache_read}
        }
    })
}

fn chat_response_to_responses(resp: &Value, model: &str) -> Value {
    let choice = resp.get("choices").and_then(|c| c.as_array()).and_then(|a| a.first()).cloned().unwrap_or(Value::Null);
    let message = choice.get("message").cloned().unwrap_or(Value::Null);
    let mut output = Vec::new();
    let text = message.get("content").and_then(|c| c.as_str()).unwrap_or("");
    if !text.is_empty() {
        output.push(json!({
            "id": "msg_0",
            "type": "message",
            "role": "assistant",
            "status": "completed",
            "content": [{"type": "output_text", "text": text, "annotations": []}]
        }));
    }
    if let Some(calls) = message.get("tool_calls").and_then(|c| c.as_array()) {
        for call in calls {
            output.push(json!({
                "id": call.get("id").and_then(|v| v.as_str()).unwrap_or("fc_0"),
                "type": "function_call",
                "status": "completed",
                "call_id": call.get("id").and_then(|v| v.as_str()).unwrap_or(""),
                "name": call.pointer("/function/name").and_then(|v| v.as_str()).unwrap_or(""),
                "arguments": tool_call_arguments(call),
            }));
        }
    }
    let usage = extract_usage_from_json(Protocol::OpenAIChat, resp);
    let finish = choice.get("finish_reason").and_then(|v| v.as_str()).unwrap_or("stop");
    let status = if finish == "length" { "incomplete" } else { "completed" };
    json!({
        "id": resp.get("id").and_then(|v| v.as_str()).map(|s| format!("resp_{s}")).unwrap_or_else(|| "resp_0".into()),
        "object": "response",
        "created_at": chrono::Utc::now().timestamp(),
        "status": status,
        "model": model,
        "output": output,
        "usage": {
            "input_tokens": usage.prompt_tokens,
            "output_tokens": usage.completion_tokens,
            "total_tokens": usage.total_tokens,
            "input_tokens_details": {"cached_tokens": usage.cached_tokens},
            "output_tokens_details": {"reasoning_tokens": 0}
        }
    })
}

fn anthropic_response_to_responses(resp: &Value, model: &str) -> Value {
    let chat = anthropic_response_to_chat(resp, model);
    chat_response_to_responses(&chat, model)
}

fn responses_response_to_chat(resp: &Value, model: &str) -> Value {
    let mut text = String::new();
    let mut tool_calls = Vec::new();
    if let Some(items) = resp.get("output").and_then(|o| o.as_array()) {
        for item in items {
            match item.get("type").and_then(|t| t.as_str()).unwrap_or("") {
                "message" => {
                    if let Some(content) = item.get("content").and_then(|c| c.as_array()) {
                        for part in content {
                            if let Some(t) = part.get("text").and_then(|t| t.as_str()) {
                                text.push_str(t);
                            }
                        }
                    }
                }
                "function_call" => {
                    tool_calls.push(json!({
                        "id": item.get("call_id").or_else(|| item.get("id")).and_then(|v| v.as_str()).unwrap_or(""),
                        "type": "function",
                        "function": {
                            "name": item.get("name").and_then(|v| v.as_str()).unwrap_or(""),
                            "arguments": item.get("arguments").and_then(|v| v.as_str()).unwrap_or("{}")
                        }
                    }));
                }
                "web_search_call" => {
                    if let Some(sources) = item
                        .pointer("/action/sources")
                        .and_then(|s| s.as_array())
                    {
                        for source in sources {
                            let url = source.get("url").and_then(|v| v.as_str()).unwrap_or("");
                            if url.is_empty() {
                                continue;
                            }
                            let title = source.get("title").and_then(|v| v.as_str()).unwrap_or(url);
                            if !text.is_empty() {
                                text.push('\n');
                            }
                            text.push_str(&format!("[{title}]({url})"));
                        }
                    }
                }
                _ => {}
            }
        }
    }
    let status = resp.get("status").and_then(|v| v.as_str()).unwrap_or("completed");
    let finish_reason = if status == "incomplete" { "length" } else if !tool_calls.is_empty() { "tool_calls" } else { "stop" };
    let usage = extract_usage_from_json(Protocol::OpenAIResponse, resp);
    let message = if tool_calls.is_empty() {
        json!({"role": "assistant", "content": text})
    } else {
        json!({"role": "assistant", "content": if text.is_empty() { Value::Null } else { Value::String(text) }, "tool_calls": tool_calls})
    };
    json!({
        "id": resp.get("id").and_then(|v| v.as_str()).unwrap_or("chatcmpl-0"),
        "object": "chat.completion",
        "created": chrono::Utc::now().timestamp(),
        "model": model,
        "choices": [{"index": 0, "message": message, "finish_reason": finish_reason}],
        "usage": {
            "prompt_tokens": usage.prompt_tokens,
            "completion_tokens": usage.completion_tokens,
            "total_tokens": usage.total_tokens,
            "prompt_tokens_details": {"cached_tokens": usage.cached_tokens}
        }
    })
}

fn responses_response_to_anthropic(resp: &Value, model: &str) -> Value {
    let chat = responses_response_to_chat(resp, model);
    chat_response_to_anthropic(&chat, model)
}

/// Convert a non-streaming upstream response body into the client protocol.
/// Returns (converted body, usage from upstream).
pub fn convert_response(
    client: Protocol,
    upstream: Protocol,
    body: &Value,
    client_model: &str,
) -> Result<(Value, LlmUsage), String> {
    let usage = extract_usage_from_json(upstream, body);
    if client == upstream {
        return Ok((body.clone(), usage));
    }
    let converted = match (upstream, client) {
        (Protocol::OpenAIChat, Protocol::Anthropic) => chat_response_to_anthropic(body, client_model),
        (Protocol::OpenAIChat, Protocol::OpenAIResponse) => chat_response_to_responses(body, client_model),
        (Protocol::Anthropic, Protocol::OpenAIChat) => anthropic_response_to_chat(body, client_model),
        (Protocol::Anthropic, Protocol::OpenAIResponse) => anthropic_response_to_responses(body, client_model),
        (Protocol::OpenAIResponse, Protocol::OpenAIChat) => responses_response_to_chat(body, client_model),
        (Protocol::OpenAIResponse, Protocol::Anthropic) => responses_response_to_anthropic(body, client_model),
        _ => body.clone(),
    };
    Ok((converted, usage))
}

// ---------------------------------------------------------------------------
// SSE stream event conversion
// ---------------------------------------------------------------------------

/// A parsed SSE frame: optional `event:` name, optional `id:`, data payload.
#[derive(Debug, Clone, Default)]
pub struct SseFrame {
    pub event: Option<String>,
    pub id: Option<String>,
    pub data: String,
}

impl SseFrame {
    pub fn encode(&self) -> String {
        let mut out = String::new();
        if let Some(id) = &self.id {
            out.push_str(&format!("id: {id}\n"));
        }
        if let Some(event) = &self.event {
            out.push_str(&format!("event: {event}\n"));
        }
        for line in self.data.split('\n') {
            out.push_str(&format!("data: {line}\n"));
        }
        out.push('\n');
        out
    }
}

/// Incremental SSE frame parser (fed raw chunks from the upstream body).
#[derive(Debug, Default)]
pub struct SseParser {
    buffer: Vec<u8>,
}

impl SseParser {
    pub fn feed(&mut self, chunk: &[u8]) -> Vec<SseFrame> {
        self.buffer.extend_from_slice(chunk);
        let mut frames = Vec::new();
        loop {
            // Find frame boundary: \n\n or \r\n\r\n
            let text = String::from_utf8_lossy(&self.buffer).to_string();
            let Some((idx, sep_len)) = find_frame_boundary(&text) else {
                break;
            };
            let frame_text = text[..idx].to_string();
            // Consume boundary bytes (operate on original byte buffer).
            let consumed = text[..idx + sep_len].len();
            self.buffer.drain(..consumed.min(self.buffer.len()));
            if let Some(frame) = parse_sse_frame(&frame_text) {
                frames.push(frame);
            }
        }
        frames
    }

    /// Flush any trailing data (when upstream closes without final blank line).
    pub fn finish(&mut self) -> Option<SseFrame> {
        if self.buffer.is_empty() {
            return None;
        }
        let text = String::from_utf8_lossy(&self.buffer).to_string();
        self.buffer.clear();
        parse_sse_frame(&text)
    }
}

fn find_frame_boundary(text: &str) -> Option<(usize, usize)> {
    let mut best: Option<(usize, usize)> = None;
    for (pat, len) in [("\r\n\r\n", 4usize), ("\n\n", 2usize)] {
        if let Some(pos) = text.find(pat) {
            if best.map(|(b, _)| pos < b).unwrap_or(true) {
                best = Some((pos, len));
            }
        }
    }
    best
}

fn parse_sse_frame(text: &str) -> Option<SseFrame> {
    let mut frame = SseFrame::default();
    let mut data_lines: Vec<&str> = Vec::new();
    let mut saw_field = false;
    for raw_line in text.lines() {
        let line = raw_line.strip_suffix('\r').unwrap_or(raw_line);
        if line.is_empty() || line.starts_with(':') {
            continue;
        }
        let (field, value) = match line.split_once(':') {
            Some((f, v)) => (f, v.strip_prefix(' ').unwrap_or(v)),
            None => (line, ""),
        };
        saw_field = true;
        match field {
            "event" => frame.event = Some(value.to_string()),
            "id" => frame.id = Some(value.to_string()),
            "data" => data_lines.push(value),
            _ => {}
        }
    }
    if !saw_field {
        return None;
    }
    frame.data = data_lines.join("\n");
    Some(frame)
}

/// True when a client-protocol frame terminates the stream or is an error event.
/// Returns Ok(is_last) or Err(error message) for a terminal error event.
pub fn inspect_stream_frame(client: Protocol, frame: &SseFrame) -> Result<bool, String> {
    if frame.data.is_empty() {
        return Ok(false);
    }
    match client {
        Protocol::OpenAIChat => {
            if frame.data.trim() == "[DONE]" {
                return Ok(true);
            }
            let Ok(v) = serde_json::from_str::<Value>(&frame.data) else {
                return Err(format!("decode openai stream event: {}", frame.data));
            };
            let err = v.get("error");
            let is_err = frame.event.as_deref() == Some("error")
                || err.and_then(|e| e.get("message")).and_then(|m| m.as_str()).map(|s| !s.is_empty()).unwrap_or(false)
                || err.and_then(|e| e.get("type")).and_then(|m| m.as_str()).map(|s| !s.is_empty()).unwrap_or(false)
                || err.and_then(|e| e.get("code")).and_then(|m| m.as_str()).map(|s| !s.is_empty()).unwrap_or(false);
            if is_err {
                let msg = err
                    .and_then(|e| e.get("message"))
                    .and_then(|m| m.as_str())
                    .filter(|s| !s.is_empty())
                    .unwrap_or("openai stream error");
                return Err(msg.to_string());
            }
            Ok(false)
        }
        Protocol::OpenAIResponse => {
            let Ok(v) = serde_json::from_str::<Value>(&frame.data) else {
                return Err(format!("decode responses stream event: {}", frame.data));
            };
            let ty = v.get("type").and_then(|t| t.as_str()).unwrap_or("");
            match ty {
                "response.completed" => {
                    let status = v.pointer("/response/status").and_then(|s| s.as_str()).unwrap_or("completed");
                    if status.is_empty() || status == "completed" {
                        Ok(true)
                    } else if let Some(err) = v.pointer("/response/error") {
                        Err(err.get("message").and_then(|m| m.as_str()).unwrap_or("response error").to_string())
                    } else {
                        Err(format!("response {status}"))
                    }
                }
                "response.failed" => {
                    let msg = v.pointer("/response/error/message").and_then(|m| m.as_str()).unwrap_or("response failed");
                    Err(msg.to_string())
                }
                "response.incomplete" => {
                    let reason = v.pointer("/response/incomplete_details/reason").and_then(|r| r.as_str()).unwrap_or("");
                    if reason.is_empty() {
                        Err("response incomplete".into())
                    } else {
                        Err(format!("response incomplete: {reason}"))
                    }
                }
                "response.cancelled" => Err("response cancelled".into()),
                "error" => {
                    let msg = v
                        .get("message")
                        .and_then(|m| m.as_str())
                        .or_else(|| v.pointer("/error/message").and_then(|m| m.as_str()))
                        .unwrap_or("responses stream error");
                    Err(msg.to_string())
                }
                _ => Ok(false),
            }
        }
        Protocol::Anthropic => {
            let Ok(v) = serde_json::from_str::<Value>(&frame.data) else {
                return Err(format!("decode anthropic stream event: {}", frame.data));
            };
            let ty = v.get("type").and_then(|t| t.as_str()).unwrap_or("");
            if ty.is_empty() {
                return Err("anthropic stream event type is empty".into());
            }
            if let Some(ev) = &frame.event {
                if !ev.is_empty() && ev != ty {
                    return Err(format!("anthropic stream event type mismatch: {ev} != {ty}"));
                }
            }
            match ty {
                "message_stop" => Ok(true),
                "error" => {
                    let msg = v.pointer("/error/message").and_then(|m| m.as_str()).unwrap_or("anthropic stream error");
                    Err(msg.to_string())
                }
                _ => Ok(false),
            }
        }
    }
}

/// Stateful stream converter from upstream protocol frames to client protocol frames.
pub struct StreamConverter {
    pub client: Protocol,
    pub upstream: Protocol,
    pub model: String,
    started: bool,
    finished: bool,
    block_index: usize,
    text_block_started: bool,
    tool_block_index: Option<usize>,
    tool_block_open: bool,
    resp_output_index: usize,
    resp_text_started: bool,
    resp_message_id: String,
    chat_id: String,
    created: i64,
    anthropic_input_tokens: i64,
    anthropic_cache_read: i64,
    anthropic_cache_write: i64,
    anthropic_stop_reason: Option<String>,
    anthropic_usage: Option<LlmUsage>,
}

impl StreamConverter {
    pub fn new(client: Protocol, upstream: Protocol, model: &str) -> Self {
        Self {
            client,
            upstream,
            model: model.to_string(),
            started: false,
            finished: false,
            block_index: 0,
            text_block_started: false,
            tool_block_index: None,
            tool_block_open: false,
            resp_output_index: 0,
            resp_text_started: false,
            resp_message_id: format!("resp_{}", uuid_like()),
            chat_id: format!("chatcmpl-{}", uuid_like()),
            created: chrono::Utc::now().timestamp(),
            anthropic_input_tokens: 0,
            anthropic_cache_read: 0,
            anthropic_cache_write: 0,
            anthropic_stop_reason: None,
            anthropic_usage: None,
        }
    }

    fn record_anthropic_usage(&mut self, usage: LlmUsage) {
        let current = self.anthropic_usage.get_or_insert(usage);
        current.prompt_tokens = current.prompt_tokens.max(usage.prompt_tokens);
        current.completion_tokens = current.completion_tokens.max(usage.completion_tokens);
        current.total_tokens = current.total_tokens.max(usage.total_tokens);
        current.cached_tokens = current.cached_tokens.max(usage.cached_tokens);
        current.write_cached_tokens = current.write_cached_tokens.max(usage.write_cached_tokens);
    }

    fn close_anthropic_block(&mut self, out: &mut Vec<SseFrame>) {
        if self.text_block_started || self.tool_block_open {
            let index = self.tool_block_index.unwrap_or(self.block_index);
            out.push(self.data_frame(
                Some("content_block_stop"),
                json!({"type":"content_block_stop","index": index}),
            ));
            self.text_block_started = false;
            self.tool_block_open = false;
            self.tool_block_index = None;
            self.block_index = index + 1;
        }
    }

    fn finish_anthropic(&mut self) -> Vec<SseFrame> {
        if self.finished || self.client != Protocol::Anthropic || self.upstream != Protocol::OpenAIChat {
            return Vec::new();
        }
        let mut out = Vec::new();
        self.close_anthropic_block(&mut out);
        let usage = self.anthropic_usage.unwrap_or_default();
        let stop_reason = self.anthropic_stop_reason.as_deref().unwrap_or("end_turn");
        let mut usage_json = json!({"output_tokens": usage.completion_tokens});
        if usage.prompt_tokens > 0 {
            usage_json["input_tokens"] = json!(usage.prompt_tokens);
        }
        out.push(self.data_frame(
            Some("message_delta"),
            json!({
                "type":"message_delta",
                "delta":{"stop_reason": stop_reason,"stop_sequence":Value::Null},
                "usage": usage_json
            }),
        ));
        out.push(self.data_frame(Some("message_stop"), json!({"type":"message_stop"})));
        self.finished = true;
        out
    }

    pub fn finish(&mut self) -> Vec<SseFrame> {
        self.finish_anthropic()
    }

    /// Convert one upstream frame into zero or more client frames.
    /// `passthrough` just re-emits the original frame.
    pub fn convert(&mut self, frame: &SseFrame) -> Vec<SseFrame> {
        if self.client == self.upstream {
            return vec![frame.clone()];
        }
        if frame.data.is_empty() {
            return Vec::new();
        }
        if self.client == Protocol::Anthropic
            && self.upstream == Protocol::OpenAIChat
            && frame.data.trim() == "[DONE]"
        {
            return self.finish_anthropic();
        }
        if self.client == Protocol::OpenAIChat {
            self.to_chat(frame)
        } else if self.client == Protocol::Anthropic {
            self.to_anthropic(frame)
        } else {
            self.to_responses(frame)
        }
    }

    fn data_frame(&self, event: Option<&str>, value: Value) -> SseFrame {
        SseFrame {
            event: event.map(|s| s.to_string()),
            id: None,
            data: serde_json::to_string(&value).unwrap_or_else(|_| "{}".into()),
        }
    }

    // --- to OpenAI Chat ---
    #[allow(clippy::wrong_self_convention)]
    fn to_chat(&mut self, frame: &SseFrame) -> Vec<SseFrame> {
        let Ok(v) = serde_json::from_str::<Value>(&frame.data) else {
            return Vec::new();
        };
        match self.upstream {
            Protocol::OpenAIResponse => {
                let ty = v.get("type").and_then(|t| t.as_str()).unwrap_or("");
                let mut out = Vec::new();
                match ty {
                    "response.output_text.delta" | "response.refusal.delta" => {
                        let delta = v.get("delta").and_then(|d| d.as_str()).unwrap_or("");
                        out.push(self.chat_chunk(json!({"role":"assistant","content": delta}), None, false));
                    }
                    "response.reasoning_summary_text.delta" | "response.reasoning_text.delta" => {
                        let delta = v.get("delta").and_then(|d| d.as_str()).unwrap_or("");
                        out.push(self.chat_chunk(json!({"role":"assistant","reasoning_content": delta}), None, false));
                    }
                    "response.output_item.added" => {
                        if let Some(item) = v.get("item") {
                            if item.get("type").and_then(|t| t.as_str()) == Some("function_call") {
                                let call_id = item.get("call_id").or_else(|| item.get("id")).and_then(|x| x.as_str()).unwrap_or("");
                                out.push(self.chat_chunk(json!({
                                    "role": "assistant",
                                    "tool_calls": [{
                                        "index": 0,
                                        "id": call_id,
                                        "type": "function",
                                        "function": {"name": item.get("name").and_then(|n| n.as_str()).unwrap_or(""), "arguments": ""}
                                    }]
                                }), None, false));
                            }
                        }
                    }
                    "response.function_call_arguments.delta" => {
                        let delta = v.get("delta").and_then(|d| d.as_str()).unwrap_or("");
                        out.push(self.chat_chunk(json!({
                            "tool_calls": [{
                                "index": 0,
                                "function": {"arguments": delta}
                            }]
                        }), None, false));
                    }
                    "response.completed" => {
                        let usage = extract_usage_from_json(Protocol::OpenAIResponse, &v);
                        out.push(SseFrame { event: None, id: None, data: "[DONE]".into() });
                        let mut chunk = json!({
                            "id": self.chat_id,
                            "object": "chat.completion.chunk",
                            "created": self.created,
                            "model": self.model,
                            "choices": [{"index":0,"delta":{},"finish_reason":"stop"}],
                            "usage": {
                                "prompt_tokens": usage.prompt_tokens,
                                "completion_tokens": usage.completion_tokens,
                                "total_tokens": usage.total_tokens,
                                "prompt_tokens_details": {"cached_tokens": usage.cached_tokens}
                            }
                        });
                        if let Some(obj) = chunk.as_object_mut() {
                            obj.insert("choices".into(), json!([{"index":0,"delta":{},"finish_reason":"stop"}]));
                        }
                        // Emit final usage chunk BEFORE [DONE].
                        out.clear();
                        out.push(self.data_frame(None, chunk));
                        out.push(SseFrame { event: None, id: None, data: "[DONE]".into() });
                        self.finished = true;
                    }
                    "response.failed" | "error" => {
                        let msg = v
                            .pointer("/response/error/message")
                            .or_else(|| v.get("message"))
                            .and_then(|m| m.as_str())
                            .unwrap_or("upstream error");
                        out.push(self.data_frame(None, json!({"error": {"message": msg, "type": "upstream_error"}})));
                    }
                    _ => {}
                }
                out
            }
            Protocol::Anthropic => {
                let ty = v.get("type").and_then(|t| t.as_str()).unwrap_or("");
                let mut out = Vec::new();
                match ty {
                    "message_start" => {
                        let id = v.pointer("/message/id").and_then(|x| x.as_str()).unwrap_or("chatcmpl-0");
                        self.chat_id = id.to_string();
                        let u = extract_usage_from_json(Protocol::Anthropic, &v);
                        self.anthropic_input_tokens = u.prompt_tokens;
                        self.anthropic_cache_read = u.cached_tokens;
                        self.anthropic_cache_write = u.write_cached_tokens;
                        out.push(self.chat_chunk(json!({"role":"assistant","content":""}), None, false));
                    }
                    "content_block_start" => {
                        let cb = v.get("content_block").cloned().unwrap_or(Value::Null);
                        if cb.get("type").and_then(|t| t.as_str()) == Some("tool_use") {
                            out.push(self.chat_chunk(json!({
                                "role": "assistant",
                                "tool_calls": [{
                                    "index": 0,
                                    "id": cb.get("id").and_then(|x| x.as_str()).unwrap_or(""),
                                    "type": "function",
                                    "function": {"name": cb.get("name").and_then(|x| x.as_str()).unwrap_or(""), "arguments": ""}
                                }]
                            }), None, false));
                        } else if let Some(t) = cb.get("text").and_then(|x| x.as_str()) {
                            if !t.is_empty() {
                                out.push(self.chat_chunk(json!({"role":"assistant","content": t}), None, false));
                            }
                        } else if let Some(t) = cb.get("thinking").and_then(|x| x.as_str()) {
                            if !t.is_empty() {
                                out.push(self.chat_chunk(json!({"role":"assistant","reasoning_content": t}), None, false));
                            }
                        }
                    }
                    "content_block_delta" => {
                        if let Some(delta) = v.get("delta") {
                            match delta.get("type").and_then(|t| t.as_str()).unwrap_or("") {
                                "text_delta" => {
                                    let t = delta.get("text").and_then(|x| x.as_str()).unwrap_or("");
                                    out.push(self.chat_chunk(json!({"content": t}), None, false));
                                }
                                "thinking_delta" => {
                                    let t = delta.get("thinking").and_then(|x| x.as_str()).unwrap_or("");
                                    out.push(self.chat_chunk(json!({"reasoning_content": t}), None, false));
                                }
                                "input_json_delta" => {
                                    let t = delta.get("partial_json").and_then(|x| x.as_str()).unwrap_or("");
                                    out.push(self.chat_chunk(json!({
                                        "tool_calls": [{"index": 0, "function": {"arguments": t}}]
                                    }), None, false));
                                }
                                _ => {}
                            }
                        }
                    }
                    "message_delta" => {
                        let stop_reason = v.pointer("/delta/stop_reason").and_then(|x| x.as_str()).unwrap_or("end_turn");
                        let fr = match stop_reason {
                            "max_tokens" => "length",
                            "tool_use" => "tool_calls",
                            _ => "stop",
                        };
                        let usage = extract_usage_from_json(Protocol::Anthropic, &v);
                        out.push(self.chat_chunk(json!({}), Some(fr), false));
                        if usage.completion_tokens > 0 {
                            let prompt_tokens = if usage.prompt_tokens > 0 {
                                usage.prompt_tokens
                            } else {
                                self.anthropic_input_tokens
                            };
                            let cached_tokens = if usage.prompt_tokens > 0 {
                                usage.cached_tokens
                            } else {
                                self.anthropic_cache_read + self.anthropic_cache_write
                            };
                            out.push(self.data_frame(None, json!({
                                "id": self.chat_id,
                                "object": "chat.completion.chunk",
                                "created": self.created,
                                "model": self.model,
                                "choices": [],
                                "usage": {
                                    "prompt_tokens": prompt_tokens,
                                    "completion_tokens": usage.completion_tokens,
                                    "total_tokens": prompt_tokens + usage.completion_tokens,
                                    "prompt_tokens_details": {"cached_tokens": cached_tokens}
                                }
                            })));
                        }
                    }
                    "message_stop" => {
                        out.push(SseFrame { event: None, id: None, data: "[DONE]".into() });
                        self.finished = true;
                    }
                    "error" => {
                        let msg = v.pointer("/error/message").and_then(|x| x.as_str()).unwrap_or("anthropic error");
                        out.push(self.data_frame(None, json!({"error": {"message": msg, "type": "upstream_error"}})));
                    }
                    _ => {}
                }
                out
            }
            _ => Vec::new(),
        }
    }

    fn chat_chunk(&self, delta: Value, finish_reason: Option<&str>, _usage: bool) -> SseFrame {
        let chunk = json!({
            "id": self.chat_id,
            "object": "chat.completion.chunk",
            "created": self.created,
            "model": self.model,
            "choices": [{
                "index": 0,
                "delta": delta,
                "finish_reason": finish_reason
            }]
        });
        self.data_frame(None, chunk)
    }

    // --- to Anthropic ---
    #[allow(clippy::wrong_self_convention)]
    fn to_anthropic(&mut self, frame: &SseFrame) -> Vec<SseFrame> {
        let Ok(v) = serde_json::from_str::<Value>(&frame.data) else {
            return Vec::new();
        };
        let mut out = Vec::new();
        if !self.started {
            self.started = true;
            let msg_id = format!("msg_{}", uuid_like());
            out.push(self.data_frame(
                Some("message_start"),
                json!({
                    "type": "message_start",
                    "message": {
                        "id": msg_id,
                        "type": "message",
                        "role": "assistant",
                        "model": self.model,
                        "content": [],
                        "stop_reason": Value::Null,
                        "stop_sequence": Value::Null,
                        "usage": {"input_tokens": 0, "output_tokens": 0}
                    }
                }),
            ));
        }
        match self.upstream {
            Protocol::OpenAIChat => {
                if let Some(choice) = v.pointer("/choices/0") {
                    if let Some(delta) = choice.get("delta") {
                        if let Some(text) = delta.get("content").and_then(|c| c.as_str()) {
                            if !text.is_empty() {
                                if !self.text_block_started {
                                    self.text_block_started = true;
                                    out.push(self.data_frame(
                                        Some("content_block_start"),
                                        json!({"type":"content_block_start","index": self.block_index, "content_block":{"type":"text","text":""}}),
                                    ));
                                }
                                out.push(self.data_frame(
                                    Some("content_block_delta"),
                                    json!({"type":"content_block_delta","index": self.block_index, "delta":{"type":"text_delta","text": text}}),
                                ));
                            }
                        }
                        if let Some(rc) = delta.get("reasoning_content").and_then(|c| c.as_str()) {
                            if !rc.is_empty() {
                                if !self.text_block_started {
                                    self.text_block_started = true;
                                    out.push(self.data_frame(
                                        Some("content_block_start"),
                                        json!({"type":"content_block_start","index": self.block_index, "content_block":{"type":"thinking","thinking":""}}),
                                    ));
                                }
                                out.push(self.data_frame(
                                    Some("content_block_delta"),
                                    json!({"type":"content_block_delta","index": self.block_index, "delta":{"type":"thinking_delta","thinking": rc}}),
                                ));
                            }
                        }
                        if let Some(calls) = delta.get("tool_calls").and_then(|c| c.as_array()) {
                            for call in calls {
                                if let Some(id) = call.get("id").and_then(|x| x.as_str()) {
                                    if self.tool_block_open {
                                        out.push(self.data_frame(Some("content_block_stop"), json!({"type":"content_block_stop","index": self.tool_block_index.unwrap_or(self.block_index)})));
                                        self.block_index += 1;
                                    }
                                    self.tool_block_open = true;
                                    self.tool_block_index = Some(self.block_index);
                                    out.push(self.data_frame(
                                        Some("content_block_start"),
                                        json!({"type":"content_block_start","index": self.block_index, "content_block":{
                                            "type":"tool_use",
                                            "id": id,
                                            "name": call.pointer("/function/name").and_then(|x| x.as_str()).unwrap_or(""),
                                            "input": {}
                                        }}),
                                    ));
                                }
                                if let Some(args) = call.pointer("/function/arguments").and_then(|x| x.as_str()) {
                                    if !args.is_empty() {
                                        out.push(self.data_frame(
                                            Some("content_block_delta"),
                                            json!({"type":"content_block_delta","index": self.block_index, "delta":{"type":"input_json_delta","partial_json": args}}),
                                        ));
                                    }
                                }
                            }
                        }
                        if let Some(fr) = choice.get("finish_reason").and_then(|f| f.as_str()) {
                            let stop_reason = map_finish_reason(fr);
                            let stop_reason = match stop_reason {
                                "length" => "max_tokens",
                                "tool_calls" => "tool_use",
                                _ => "end_turn",
                            };
                            self.anthropic_stop_reason = Some(stop_reason.to_string());
                        }
                    }
                }
                if v.get("usage").map(|u| !u.is_null()).unwrap_or(false) {
                    self.record_anthropic_usage(extract_usage_from_json(Protocol::OpenAIChat, &v));
                }
            }
            Protocol::OpenAIResponse => {
                let ty = v.get("type").and_then(|t| t.as_str()).unwrap_or("");
                match ty {
                    "response.output_text.delta" => {
                        let text = v.get("delta").and_then(|d| d.as_str()).unwrap_or("");
                        if !self.text_block_started {
                            self.text_block_started = true;
                            out.push(self.data_frame(
                                Some("content_block_start"),
                                json!({"type":"content_block_start","index": self.block_index, "content_block":{"type":"text","text":""}}),
                            ));
                        }
                        out.push(self.data_frame(
                            Some("content_block_delta"),
                            json!({"type":"content_block_delta","index": self.block_index, "delta":{"type":"text_delta","text": text}}),
                        ));
                    }
                    "response.completed" => {
                        out.push(self.data_frame(Some("content_block_stop"), json!({"type":"content_block_stop","index": self.block_index})));
                        let usage = extract_usage_from_json(Protocol::OpenAIResponse, &v);
                        out.push(self.data_frame(
                            Some("message_delta"),
                            json!({"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":Value::Null},"usage":{"output_tokens": usage.completion_tokens,"input_tokens": usage.prompt_tokens}}),
                        ));
                        out.push(self.data_frame(Some("message_stop"), json!({"type":"message_stop"})));
                        self.finished = true;
                    }
                    "error" => {
                        let msg = v.get("message").and_then(|m| m.as_str()).unwrap_or("upstream error");
                        out.push(self.data_frame(Some("error"), json!({"type":"error","error":{"type":"api_error","message": msg}})));
                    }
                    _ => {}
                }
            }
            _ => {}
        }
        out
    }

    // --- to OpenAI Responses ---
    #[allow(clippy::wrong_self_convention)]
    fn to_responses(&mut self, frame: &SseFrame) -> Vec<SseFrame> {
        let Ok(v) = serde_json::from_str::<Value>(&frame.data) else {
            return Vec::new();
        };
        let mut out = Vec::new();
        if !self.started {
            self.started = true;
            out.push(self.data_frame(
                Some("response.created"),
                json!({"type":"response.created","response":{
                    "id": self.resp_message_id,
                    "object":"response",
                    "created_at": self.created,
                    "status":"in_progress",
                    "model": self.model,
                    "output":[]
                }}),
            ));
        }
        match self.upstream {
            Protocol::OpenAIChat => {
                if frame.data.trim() == "[DONE]" {
                    out.push(self.data_frame(
                        Some("response.output_text.done"),
                        json!({"type":"response.output_text.done","item_id":"msg_0","output_index":0,"content_index":0,"text":""}),
                    ));
                    out.push(self.data_frame(
                        Some("response.completed"),
                        json!({"type":"response.completed","response":{
                            "id": self.resp_message_id,
                            "object":"response",
                            "created_at": self.created,
                            "status":"completed",
                            "model": self.model,
                            "output":[{
                                "id":"msg_0","type":"message","role":"assistant","status":"completed",
                                "content":[{"type":"output_text","text":""}]
                            }],
                            "usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}
                        }}),
                    ));
                    self.finished = true;
                    return out;
                }
                if let Some(choice) = v.pointer("/choices/0") {
                    if let Some(delta) = choice.get("delta") {
                        if let Some(text) = delta.get("content").and_then(|c| c.as_str()) {
                            if !text.is_empty() {
                                if !self.resp_text_started {
                                    self.resp_text_started = true;
                                    self.resp_output_index = 0;
                                    out.push(self.data_frame(
                                        Some("response.output_item.added"),
                                        json!({"type":"response.output_item.added","output_index": self.resp_output_index, "item":{
                                            "id":"msg_0","type":"message","role":"assistant","status":"in_progress","content":[]
                                        }}),
                                    ));
                                    out.push(self.data_frame(
                                        Some("response.content_part.added"),
                                        json!({"type":"response.content_part.added","item_id":"msg_0","output_index": self.resp_output_index,"content_index":0,"part":{"type":"output_text","text":""}}),
                                    ));
                                }
                                out.push(self.data_frame(
                                    Some("response.output_text.delta"),
                                    json!({"type":"response.output_text.delta","item_id":"msg_0","output_index": self.resp_output_index,"content_index":0,"delta": text}),
                                ));
                            }
                        }
                    }
                }
                if v.get("usage").map(|u| !u.is_null()).unwrap_or(false) {
                    let usage = extract_usage_from_json(Protocol::OpenAIChat, &v);
                    out.push(self.data_frame(
                        Some("response.completed"),
                        json!({"type":"response.completed","response":{
                            "id": self.resp_message_id,
                            "object":"response",
                            "created_at": self.created,
                            "status":"completed",
                            "model": self.model,
                            "output":[],
                            "usage":{
                                "input_tokens": usage.prompt_tokens,
                                "output_tokens": usage.completion_tokens,
                                "total_tokens": usage.total_tokens,
                                "input_tokens_details":{"cached_tokens": usage.cached_tokens}
                            }
                        }}),
                    ));
                    self.finished = true;
                }
            }
            Protocol::Anthropic => {
                let ty = v.get("type").and_then(|t| t.as_str()).unwrap_or("");
                match ty {
                    "content_block_delta" => {
                        if let Some(delta) = v.get("delta") {
                            if delta.get("type").and_then(|t| t.as_str()) == Some("text_delta") {
                                let text = delta.get("text").and_then(|x| x.as_str()).unwrap_or("");
                                if !self.resp_text_started {
                                    self.resp_text_started = true;
                                    out.push(self.data_frame(
                                        Some("response.output_item.added"),
                                        json!({"type":"response.output_item.added","output_index":0,"item":{
                                            "id":"msg_0","type":"message","role":"assistant","status":"in_progress","content":[]
                                        }}),
                                    ));
                                    out.push(self.data_frame(
                                        Some("response.content_part.added"),
                                        json!({"type":"response.content_part.added","item_id":"msg_0","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}),
                                    ));
                                }
                                out.push(self.data_frame(
                                    Some("response.output_text.delta"),
                                    json!({"type":"response.output_text.delta","item_id":"msg_0","output_index":0,"content_index":0,"delta": text}),
                                ));
                            }
                        }
                    }
                    "message_delta" => {
                        let usage = extract_usage_from_json(Protocol::Anthropic, &v);
                        out.push(self.data_frame(
                            Some("response.completed"),
                            json!({"type":"response.completed","response":{
                                "id": self.resp_message_id,
                                "object":"response",
                                "created_at": self.created,
                                "status":"completed",
                                "model": self.model,
                                "output":[],
                                "usage":{
                                    "input_tokens": usage.prompt_tokens,
                                    "output_tokens": usage.completion_tokens,
                                    "total_tokens": usage.total_tokens
                                }
                            }}),
                        ));
                        self.finished = true;
                    }
                    "error" => {
                        let msg = v.pointer("/error/message").and_then(|x| x.as_str()).unwrap_or("upstream error");
                        out.push(self.data_frame(Some("error"), json!({"type":"error","message": msg})));
                    }
                    _ => {}
                }
            }
            _ => {}
        }
        out
    }
}

fn uuid_like() -> String {
    use rand::Rng;
    let mut rng = rand::thread_rng();
    let bytes: [u8; 8] = rng.gen();
    hex::encode(bytes)
}

/// Convert an upstream SSE frame to a client-protocol frame when starting a buffer
/// (used for pre-read startup buffering in passthrough mode: startup frames are
/// forwarded verbatim regardless).
pub fn map_error_to_client_envelope(client: Protocol, status: u16, message: &str) -> Value {
    let error_type = if status >= 500 { "server_error" } else { "invalid_request_error" };
    match client {
        Protocol::Anthropic => json!({
            "type": "error",
            "error": {"type": if status >= 500 { "api_error" } else { "invalid_request_error" }, "message": message}
        }),
        _ => json!({
            "error": {"message": message, "type": error_type, "code": Value::Null}
        }),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn chat_to_anthropic_basic() {
        let chat = json!({
            "model": "g",
            "messages": [
                {"role": "system", "content": "be nice"},
                {"role": "user", "content": "hi"},
                {"role": "assistant", "content": "hello"},
                {"role": "user", "content": "how are you"}
            ],
            "max_tokens": 100,
            "temperature": 0.5,
            "stream": true
        });
        let anth = chat_to_anthropic(&chat, "claude-x").unwrap();
        assert_eq!(anth["model"], "claude-x");
        assert_eq!(anth["max_tokens"], 100);
        assert_eq!(anth["system"][0]["text"], "be nice");
        assert_eq!(anth["messages"].as_array().unwrap().len(), 3);
        assert_eq!(anth["messages"][0]["content"][0]["text"], "hi");
        assert_eq!(anth["stream"], true);
    }

    #[test]
    fn anthropic_to_chat_tools_and_usage() {
        let anth = json!({
            "model": "claude",
            "max_tokens": 100,
            "system": "sys",
            "messages": [
                {"role": "user", "content": "weather?"},
                {"role": "assistant", "content": [{"type":"tool_use","id":"t1","name":"get_weather","input":{"city":"HK"}}]},
                {"role": "user", "content": [{"type":"tool_result","tool_use_id":"t1","content":"sunny"}]}
            ]
        });
        let chat = anthropic_to_chat(&anth, "gpt-x", true).unwrap();
        assert_eq!(chat["model"], "gpt-x");
        let msgs = chat["messages"].as_array().unwrap();
        assert_eq!(msgs[0]["role"], "system");
        assert_eq!(msgs[2]["tool_calls"][0]["function"]["name"], "get_weather");
        assert_eq!(msgs[3]["role"], "tool");
        assert_eq!(msgs[3]["tool_call_id"], "t1");
        assert_eq!(chat["stream_options"]["include_usage"], true);
    }

    #[test]
    fn response_conversions_and_usage() {
        let anth = json!({
            "id":"msg_1","type":"message","role":"assistant","model":"claude",
            "content":[{"type":"text","text":"hello world"}],
            "stop_reason":"end_turn",
            "usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":2}
        });
        let (chat, usage) = convert_response(Protocol::OpenAIChat, Protocol::Anthropic, &anth, "gpt-4o").unwrap();
        assert_eq!(chat["choices"][0]["message"]["content"], "hello world");
        assert_eq!(chat["choices"][0]["finish_reason"], "stop");
        assert_eq!(chat["usage"]["prompt_tokens"], 12);
        assert_eq!(chat["usage"]["completion_tokens"], 5);
        assert_eq!(chat["usage"]["prompt_tokens_details"]["cached_tokens"], 2);
        assert_eq!(usage.prompt_tokens, 12);

        let chat_resp = json!({
            "id":"chatcmpl-1","object":"chat.completion","created":1,"model":"m",
            "choices":[{"index":0,"message":{"role":"assistant","content":"yo"},"finish_reason":"stop"}],
            "usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}
        });
        let (resp, _) = convert_response(Protocol::OpenAIResponse, Protocol::OpenAIChat, &chat_resp, "gpt-5").unwrap();
        assert_eq!(resp["object"], "response");
        assert_eq!(resp["output"][0]["content"][0]["text"], "yo");
        assert_eq!(resp["usage"]["input_tokens"], 3);

        let (anth_out, _) = convert_response(Protocol::Anthropic, Protocol::OpenAIChat, &chat_resp, "claude").unwrap();
        assert_eq!(anth_out["type"], "message");
        assert_eq!(anth_out["content"][0]["text"], "yo");
        assert_eq!(anth_out["usage"]["output_tokens"], 4);
    }

    #[test]
    fn request_conversion_matrix() {
        let chat = json!({"model":"g","messages":[{"role":"user","content":"hi"}],"stream":true});
        // chat client -> responses upstream
        let r = convert_request(Protocol::OpenAIChat, Protocol::OpenAIResponse, &chat, "up", true).unwrap();
        assert_eq!(r["input"], json!([{"role":"user","content":"hi"}]));
        assert_eq!(r["stream"], true);
        // responses client -> anthropic upstream
        let a = convert_request(Protocol::OpenAIResponse, Protocol::Anthropic, &r, "up", false).unwrap();
        assert_eq!(a["messages"][0]["content"][0]["text"], "hi");
        // anthropic client -> chat upstream
        let c = convert_request(Protocol::Anthropic, Protocol::OpenAIChat, &a, "up", false).unwrap();
        assert_eq!(c["model"], "up");
        assert_eq!(c["messages"][0]["role"], "user");
        assert_eq!(c["messages"][0]["content"], "hi");
    }

    #[test]
    fn extract_reasoning_effort_variants() {
        assert_eq!(extract_effective_reasoning_effort(&json!({"output_config":{"effort":"HIGH"}})), "high");
        assert_eq!(extract_effective_reasoning_effort(&json!({"reasoning":{"effort":"low"}})), "low");
        assert_eq!(extract_effective_reasoning_effort(&json!({"reasoning_effort":"medium"})), "medium");
        assert_eq!(extract_effective_reasoning_effort(&json!({"thinking":{"type":"enabled","budget_tokens":3000}})), "low");
        assert_eq!(extract_effective_reasoning_effort(&json!({"thinking":{"type":"enabled","budget_tokens":20000}})), "high");
        assert_eq!(extract_effective_reasoning_effort(&json!({"thinking":{"type":"disabled"}})), "none");
        assert_eq!(extract_effective_reasoning_effort(&json!({"thinking":{"type":"adaptive"}})), "high");
        assert_eq!(extract_effective_reasoning_effort(&json!({"model":"x"})), "");
    }

    #[test]
    fn sse_parser_and_stream_conversion() {
        let mut parser = SseParser::default();
        let frames = parser.feed(b"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"usage\":{\"input_tokens\":10}}}\n\n");
        assert_eq!(frames.len(), 1);
        assert_eq!(frames[0].event.as_deref(), Some("message_start"));

        let mut conv = StreamConverter::new(Protocol::OpenAIChat, Protocol::Anthropic, "gpt");
        let out = conv.convert(&frames[0]);
        assert!(out.iter().any(|f| f.data.contains("chat.completion.chunk")));
        let delta = SseFrame {
            event: Some("content_block_delta".into()),
            id: None,
            data: json!({"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}).to_string(),
        };
        let out = conv.convert(&delta);
        assert!(out[0].data.contains("\"content\":\"hello\""));
        let stop = SseFrame {
            event: Some("message_delta".into()),
            id: None,
            data: json!({"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}).to_string(),
        };
        let out = conv.convert(&stop);
        assert!(out.iter().any(|f| f.data.contains("\"completion_tokens\":3")));
        let msg_stop = SseFrame {
            event: Some("message_stop".into()),
            id: None,
            data: json!({"type":"message_stop"}).to_string(),
        };
        let out = conv.convert(&msg_stop);
        assert_eq!(out.last().unwrap().data, "[DONE]");
    }

    #[test]
    fn openai_chat_to_anthropic_closes_text_once_and_preserves_usage() {
        let mut conv = StreamConverter::new(Protocol::Anthropic, Protocol::OpenAIChat, "deepseek");
        let frames = [
            json!({"choices":[{"delta":{"content":"hi"}}]}),
            json!({"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}),
        ];
        let mut output = Vec::new();
        for value in frames {
            output.extend(conv.convert(&SseFrame { event: None, id: None, data: value.to_string() }));
        }
        output.extend(conv.convert(&SseFrame { event: None, id: None, data: "[DONE]".into() }));
        let events: Vec<_> = output.iter().filter_map(|frame| frame.event.as_deref()).collect();
        assert_eq!(events.iter().filter(|event| **event == "content_block_stop").count(), 1);
        assert_eq!(events.iter().filter(|event| **event == "message_delta").count(), 1);
        assert_eq!(events.iter().filter(|event| **event == "message_stop").count(), 1);
        let delta = output.iter().find(|frame| frame.event.as_deref() == Some("message_delta")).unwrap();
        assert_eq!(serde_json::from_str::<Value>(&delta.data).unwrap()["usage"]["output_tokens"], 2);
        assert_eq!(serde_json::from_str::<Value>(&delta.data).unwrap()["delta"]["stop_reason"], "end_turn");
    }

    #[test]
    fn openai_chat_to_anthropic_closes_tool_use_at_eof() {
        let mut conv = StreamConverter::new(Protocol::Anthropic, Protocol::OpenAIChat, "deepseek");
        let values = [
            json!({"choices":[{"delta":{"tool_calls":[{"id":"call-1","function":{"name":"lookup","arguments":"{}"}}]}}]}),
            json!({"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":5,"total_tokens":8}}),
        ];
        let mut output = Vec::new();
        for value in values {
            output.extend(conv.convert(&SseFrame { event: None, id: None, data: value.to_string() }));
        }
        output.extend(conv.finish());
        let events: Vec<_> = output.iter().filter_map(|frame| frame.event.as_deref()).collect();
        assert_eq!(events.iter().filter(|event| **event == "content_block_stop").count(), 1);
        assert_eq!(events.iter().filter(|event| **event == "message_delta").count(), 1);
        assert_eq!(events.iter().filter(|event| **event == "message_stop").count(), 1);
        let delta = output.iter().find(|frame| frame.event.as_deref() == Some("message_delta")).unwrap();
        assert_eq!(serde_json::from_str::<Value>(&delta.data).unwrap()["delta"]["stop_reason"], "tool_use");
    }

    #[test]
    fn stream_inspection_terminal_events() {
        let done = SseFrame { event: None, id: None, data: "[DONE]".into() };
        assert_eq!(inspect_stream_frame(Protocol::OpenAIChat, &done), Ok(true));
        let err = SseFrame { event: None, id: None, data: json!({"error":{"message":"boom"}}).to_string() };
        assert_eq!(inspect_stream_frame(Protocol::OpenAIChat, &err), Err("boom".into()));
        let completed = SseFrame { event: None, id: None, data: json!({"type":"response.completed","response":{"status":"completed"}}).to_string() };
        assert_eq!(inspect_stream_frame(Protocol::OpenAIResponse, &completed), Ok(true));
        let failed = SseFrame { event: None, id: None, data: json!({"type":"response.failed","response":{"error":{"message":"bad"}}}).to_string() };
        assert_eq!(inspect_stream_frame(Protocol::OpenAIResponse, &failed), Err("bad".into()));
        let msg_stop = SseFrame { event: Some("message_stop".into()), id: None, data: json!({"type":"message_stop"}).to_string() };
        assert_eq!(inspect_stream_frame(Protocol::Anthropic, &msg_stop), Ok(true));
        let anth_err = SseFrame { event: Some("error".into()), id: None, data: json!({"type":"error","error":{"message":"overloaded"}}).to_string() };
        assert_eq!(inspect_stream_frame(Protocol::Anthropic, &anth_err), Err("overloaded".into()));
    }

    #[test]
    fn aggregates_stream_usage() {
        let events = vec![
            (None, json!({"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}).to_string()),
        ];
        let u = aggregate_stream_usage(Protocol::OpenAIChat, &events);
        assert_eq!(u.prompt_tokens, 1);
        let anth = vec![
            (Some("message_start".into()), json!({"type":"message_start","message":{"usage":{"input_tokens":20,"output_tokens":1}}}).to_string()),
            (Some("message_delta".into()), json!({"type":"message_delta","usage":{"output_tokens":9}}).to_string()),
        ];
        let u = aggregate_stream_usage(Protocol::Anthropic, &anth);
        assert_eq!(u.prompt_tokens, 20);
        assert_eq!(u.completion_tokens, 9);
    }
}
