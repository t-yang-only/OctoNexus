//! Unified web-search tool replacement for relay requests.
//!
//! Clients that ask for a model's native web search (Anthropic
//! `web_search_20250305`, OpenAI Responses/Chat `web_search` tools or
//! `web_search_options`) are rewritten to a regular `web_search` function tool.
//! The relay executes that tool internally through the unified search API and
//! feeds the results back to the model until it produces a final answer, so the
//! upstream model's own search API is never used.

use serde_json::{json, Map, Value};

use crate::relay::transformer::{extract_usage_from_json, Protocol, SseFrame};
use crate::search::SearchResult;

pub const WEB_SEARCH_TOOL_NAME: &str = "web_search";

fn tool_description() -> &'static str {
    "Search the web for current, factual information. Returns ranked results with titles, URLs and snippets. Use this for recent events, live data, or facts that may have changed."
}

fn tool_parameters() -> Value {
    json!({
        "type": "object",
        "properties": {
            "query": {
                "type": "string",
                "description": "The web search query."
            },
            "max_results": {
                "type": "integer",
                "minimum": 1,
                "maximum": 10,
                "description": "Optional maximum number of results to return."
            },
            "include_domains": {
                "type": "array",
                "items": {"type": "string"},
                "description": "Optional domains to restrict results to."
            },
            "exclude_domains": {
                "type": "array",
                "items": {"type": "string"},
                "description": "Optional domains to exclude from results."
            },
            "days": {
                "type": "integer",
                "minimum": 1,
                "maximum": 365,
                "description": "Optional recency window in days."
            }
        },
        "required": ["query"]
    })
}

/// Normalize a tool name for loose matching: lowercase, strip common namespace
/// prefixes and treat separators (`.`, `-`, spaces, `/`) as `_`.
pub fn normalize_tool_name(name: &str) -> String {
    let lower = name.trim().to_ascii_lowercase();
    let stripped = lower
        .strip_prefix("functions.")
        .or_else(|| lower.strip_prefix("tools."))
        .or_else(|| lower.strip_prefix("tool."))
        .unwrap_or(&lower);
    let mut out = String::new();
    let mut pending_sep = false;
    for ch in stripped.chars() {
        if ch.is_ascii_alphanumeric() {
            if pending_sep && !out.is_empty() {
                out.push('_');
            }
            pending_sep = false;
            out.push(ch);
        } else {
            pending_sep = true;
        }
    }
    out
}

/// True when a tool/call name looks like a web-search tool (built-in aliases or
/// the user-configurable `search_api_tool_aliases` list).
pub fn is_search_tool_name(name: &str, aliases: &[String]) -> bool {
    let normalized = normalize_tool_name(name);
    if normalized.is_empty() {
        return false;
    }
    if normalized == "websearch"
        || normalized.starts_with("web_search")
        || normalized.starts_with("google_search")
    {
        return true;
    }
    aliases
        .iter()
        .any(|alias| normalize_tool_name(alias) == normalized)
}

fn is_native_search_type(ty: &str) -> bool {
    let normalized = normalize_tool_name(ty);
    normalized == "websearch"
        || normalized.starts_with("web_search")
        || normalized.starts_with("google_search")
}

fn is_search_tool_object(tool: &Value, aliases: &[String]) -> bool {
    let ty = tool.get("type").and_then(Value::as_str).unwrap_or("");
    if is_native_search_type(ty) {
        return true;
    }
    for key in [
        "google_search",
        "google_search_retrieval",
        "googleSearch",
        "googleSearchRetrieval",
        "web_search",
        "web_search_preview",
    ] {
        if tool.get(key).is_some() {
            return true;
        }
    }
    let name = tool
        .get("name")
        .or_else(|| tool.pointer("/function/name"))
        .and_then(Value::as_str)
        .unwrap_or("");
    !name.is_empty() && is_search_tool_name(name, aliases)
}

fn take_tools(obj: &mut Map<String, Value>) -> Vec<Value> {
    match obj.remove("tools") {
        Some(Value::Array(tools)) => tools,
        Some(value @ Value::Object(_)) => vec![value],
        _ => Vec::new(),
    }
}

fn extra_body_has_search_option(obj: &Map<String, Value>) -> bool {
    obj.get("extra_body")
        .and_then(Value::as_object)
        .and_then(|extra| extra.get("web_search_options"))
        .map(|v| !v.is_null())
        .unwrap_or(false)
}

fn remove_extra_body_search_option(obj: &mut Map<String, Value>) -> bool {
    let Some(extra) = obj.get_mut("extra_body").and_then(Value::as_object_mut) else {
        return false;
    };
    extra.remove("web_search_options").is_some()
}

fn anthropic_history_has_server_search(obj: &Map<String, Value>, aliases: &[String]) -> bool {
    let Some(messages) = obj.get("messages").and_then(Value::as_array) else {
        return false;
    };
    messages.iter().any(|message| {
        message
            .get("content")
            .and_then(Value::as_array)
            .map(|blocks| {
                blocks.iter().any(|block| {
                    let ty = block.get("type").and_then(Value::as_str).unwrap_or("");
                    if ty == "web_search_tool_result" || ty == "web_search_tool_result_error" {
                        return true;
                    }
                    if ty == "server_tool_use" {
                        let name = block.get("name").and_then(Value::as_str).unwrap_or("");
                        return is_search_tool_name(name, aliases);
                    }
                    false
                })
            })
            .unwrap_or(false)
    })
}

/// Cheap pre-check so ordinary requests never clone their body for search handling.
pub fn has_native_search_request(protocol: Protocol, body: &Value, aliases: &[String]) -> bool {
    let Some(obj) = body.as_object() else {
        return false;
    };
    if body
        .get("web_search_options")
        .map(|v| !v.is_null())
        .unwrap_or(false)
        || extra_body_has_search_option(obj)
    {
        return true;
    }
    let tools_have_search = match obj.get("tools") {
        Some(Value::Array(tools)) => tools.iter().any(|tool| is_search_tool_object(tool, aliases)),
        Some(tool @ Value::Object(_)) => is_search_tool_object(tool, aliases),
        _ => false,
    };
    if tools_have_search {
        return true;
    }
    if protocol == Protocol::Anthropic {
        return anthropic_history_has_server_search(obj, aliases);
    }
    if protocol == Protocol::OpenAIResponse {
        return obj
            .get("include")
            .and_then(Value::as_array)
            .map(|items| {
                items.iter().any(|item| {
                    item.as_str()
                        .map(|s| s.to_ascii_lowercase().contains("web_search"))
                        .unwrap_or(false)
                })
            })
            .unwrap_or(false);
    }
    false
}

/// Replace native web-search tools/options with the unified local function tool.
/// Returns true when a native search request was found and rewritten.
pub fn prepare_request(protocol: Protocol, body: &mut Value, aliases: &[String]) -> bool {
    let Some(obj) = body.as_object_mut() else {
        return false;
    };
    match protocol {
        Protocol::Anthropic => prepare_anthropic(obj, aliases),
        Protocol::OpenAIResponse => prepare_responses(obj, aliases),
        Protocol::OpenAIChat => prepare_chat(obj, aliases),
    }
}

fn prepare_anthropic(obj: &mut Map<String, Value>, aliases: &[String]) -> bool {
    let mut found = normalize_anthropic_history(obj, aliases);
    let mut kept: Vec<Value> = Vec::new();
    for tool in take_tools(obj) {
        if is_search_tool_object(&tool, aliases) {
            found = true;
            continue;
        }
        kept.push(tool);
    }
    if !found {
        return false;
    }
    kept.insert(
        0,
        json!({
            "name": WEB_SEARCH_TOOL_NAME,
            "description": tool_description(),
            "input_schema": tool_parameters(),
        }),
    );
    obj.insert("tools".into(), Value::Array(kept));
    relax_search_tool_choice(obj, Protocol::Anthropic, aliases);
    true
}

fn prepare_responses(obj: &mut Map<String, Value>, aliases: &[String]) -> bool {
    let mut found = obj.remove("web_search_options").is_some()
        || remove_extra_body_search_option(obj);
    if let Some(include) = obj.get_mut("include").and_then(Value::as_array_mut) {
        let before = include.len();
        include.retain(|item| {
            !item
                .as_str()
                .map(|s| s.to_ascii_lowercase().contains("web_search"))
                .unwrap_or(false)
        });
        if include.len() != before {
            found = true;
        }
    }
    let mut kept: Vec<Value> = Vec::new();
    for tool in take_tools(obj) {
        if is_search_tool_object(&tool, aliases) {
            found = true;
            continue;
        }
        kept.push(tool);
    }
    if !found {
        return false;
    }
    kept.insert(
        0,
        json!({
            "type": "function",
            "name": WEB_SEARCH_TOOL_NAME,
            "description": tool_description(),
            "parameters": tool_parameters(),
        }),
    );
    obj.insert("tools".into(), Value::Array(kept));
    relax_search_tool_choice(obj, Protocol::OpenAIResponse, aliases);
    true
}

fn prepare_chat(obj: &mut Map<String, Value>, aliases: &[String]) -> bool {
    let mut found = obj.remove("web_search_options").is_some()
        || remove_extra_body_search_option(obj);
    let mut kept: Vec<Value> = Vec::new();
    for tool in take_tools(obj) {
        if is_search_tool_object(&tool, aliases) {
            found = true;
            continue;
        }
        kept.push(tool);
    }
    if !found {
        return false;
    }
    kept.insert(
        0,
        json!({
            "type": "function",
            "function": {
                "name": WEB_SEARCH_TOOL_NAME,
                "description": tool_description(),
                "parameters": tool_parameters(),
            }
        }),
    );
    obj.insert("tools".into(), Value::Array(kept));
    relax_search_tool_choice(obj, Protocol::OpenAIChat, aliases);
    true
}

fn relax_search_tool_choice(
    obj: &mut Map<String, Value>,
    protocol: Protocol,
    aliases: &[String],
) {
    let Some(choice) = obj.get("tool_choice").cloned() else {
        return;
    };
    let choice_name = choice
        .get("name")
        .or_else(|| choice.pointer("/function/name"))
        .and_then(Value::as_str)
        .unwrap_or("");
    let choice_type = choice
        .get("type")
        .and_then(Value::as_str)
        .unwrap_or("");
    let forced_search = match protocol {
        Protocol::Anthropic => {
            choice_type == "any"
                || (choice_type == "tool"
                    && !choice_name.is_empty()
                    && is_search_tool_name(choice_name, aliases))
        }
        _ => {
            choice.as_str() == Some("required")
                || choice.as_str() == Some("web_search")
                || (!choice_name.is_empty() && is_search_tool_name(choice_name, aliases))
                || is_native_search_type(choice_type)
        }
    };
    if forced_search {
        let auto = match protocol {
            Protocol::Anthropic => json!({"type": "auto"}),
            _ => json!("auto"),
        };
        obj.insert("tool_choice".into(), auto);
    }
}

fn summarize_web_search_tool_result(block: &Value) -> String {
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
                if url.is_empty() && title.is_empty() {
                    continue;
                }
                lines.push(if title.is_empty() {
                    url.to_string()
                } else {
                    format!("{title} ({url})")
                });
            }
            if lines.is_empty() {
                "Web search returned no results.".to_string()
            } else {
                format!("Web search results:\n{}", lines.join("\n"))
            }
        }
        Value::Object(map) => {
            let ty = map.get("type").and_then(Value::as_str).unwrap_or("");
            if ty == "web_search_tool_result_error" {
                let code = map
                    .get("error_code")
                    .and_then(Value::as_str)
                    .unwrap_or("search_error");
                format!("Web search error: {code}")
            } else {
                content
                    .get("text")
                    .and_then(Value::as_str)
                    .unwrap_or("Web search completed.")
                    .to_string()
            }
        }
        Value::String(text) => text.clone(),
        _ => "Web search completed.".to_string(),
    }
}

fn normalize_anthropic_history(obj: &mut Map<String, Value>, aliases: &[String]) -> bool {
    let Some(messages) = obj.get_mut("messages").and_then(Value::as_array_mut) else {
        return false;
    };
    let mut changed = false;
    for message in messages {
        let Some(blocks) = message.get_mut("content").and_then(Value::as_array_mut) else {
            continue;
        };
        for block in blocks.iter_mut() {
            let ty = block
                .get("type")
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_string();
            if ty == "server_tool_use" {
                let name = block.get("name").and_then(Value::as_str).unwrap_or("");
                if is_search_tool_name(name, aliases) {
                    let id = block
                        .get("id")
                        .and_then(Value::as_str)
                        .unwrap_or("toolu_ws")
                        .to_string();
                    let input = block.get("input").cloned().unwrap_or_else(|| json!({}));
                    *block = json!({
                        "type": "tool_use",
                        "id": id,
                        "name": WEB_SEARCH_TOOL_NAME,
                        "input": input,
                    });
                    changed = true;
                }
            } else if ty == "web_search_tool_result" || ty == "web_search_tool_result_error" {
                let id = block
                    .get("tool_use_id")
                    .and_then(Value::as_str)
                    .unwrap_or("")
                    .to_string();
                let text = summarize_web_search_tool_result(block);
                *block = json!({
                    "type": "tool_result",
                    "tool_use_id": id,
                    "content": text,
                });
                changed = true;
            }
        }
    }
    changed
}

#[derive(Debug, Clone)]
pub struct SearchCall {
    pub id: String,
    pub query: String,
    pub max_results: Option<usize>,
    pub include_domains: Vec<String>,
    pub exclude_domains: Vec<String>,
    pub days: Option<i64>,
}

#[derive(Debug, Default)]
struct ParsedSearchArgs {
    query: String,
    max_results: Option<usize>,
    include_domains: Vec<String>,
    exclude_domains: Vec<String>,
    days: Option<i64>,
}

fn value_to_usize(value: &Value) -> Option<usize> {
    value
        .as_u64()
        .and_then(|v| usize::try_from(v).ok())
        .or_else(|| value.as_str().and_then(|s| s.trim().parse::<usize>().ok()))
}

fn value_to_string_list(value: &Value) -> Vec<String> {
    match value {
        Value::Array(items) => items
            .iter()
            .filter_map(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
            .collect(),
        Value::String(text) => text
            .split(|c: char| c == ',' || c == ' ' || c == '\n' || c == ';')
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
            .collect(),
        _ => Vec::new(),
    }
}

fn value_to_days(value: &Value) -> Option<i64> {
    crate::search::parse_days_value(value)
}

fn parse_call_object(map: &Map<String, Value>) -> ParsedSearchArgs {
    let query = map
        .get("query")
        .or_else(|| map.get("q"))
        .or_else(|| map.get("input"))
        .or_else(|| map.get("search_query"))
        .or_else(|| map.get("searchQuery"))
        .or_else(|| map.get("query_text"))
        .or_else(|| map.get("queryText"))
        .or_else(|| map.get("text"))
        .or_else(|| map.get("keywords"))
        .or_else(|| map.get("term"))
        .or_else(|| map.get("prompt"))
        .and_then(|v| match v {
            Value::String(s) => Some(s.trim().to_string()),
            Value::Object(inner) => inner
                .get("query")
                .or_else(|| inner.get("q"))
                .or_else(|| inner.get("text"))
                .and_then(Value::as_str)
                .map(|s| s.trim().to_string()),
            _ => None,
        })
        .unwrap_or_default();
    let max_results = map
        .get("max_results")
        .or_else(|| map.get("maxResults"))
        .or_else(|| map.get("count"))
        .or_else(|| map.get("limit"))
        .or_else(|| map.get("num_results"))
        .or_else(|| map.get("numResults"))
        .or_else(|| map.get("top_k"))
        .or_else(|| map.get("k"))
        .and_then(value_to_usize)
        .map(|n| n.clamp(1, 20));
    let include_domains = map
        .get("include_domains")
        .or_else(|| map.get("includeDomains"))
        .or_else(|| map.get("allowed_domains"))
        .or_else(|| map.get("allowedDomains"))
        .or_else(|| map.get("sites"))
        .or_else(|| map.get("include_sites"))
        .map(value_to_string_list)
        .unwrap_or_default();
    let exclude_domains = map
        .get("exclude_domains")
        .or_else(|| map.get("excludeDomains"))
        .or_else(|| map.get("blocked_domains"))
        .or_else(|| map.get("blockedDomains"))
        .or_else(|| map.get("exclude_sites"))
        .map(value_to_string_list)
        .unwrap_or_default();
    let days = map
        .get("days")
        .or_else(|| map.get("recency_days"))
        .or_else(|| map.get("recencyDays"))
        .or_else(|| map.get("recent_days"))
        .or_else(|| map.get("time_range"))
        .and_then(value_to_days);
    ParsedSearchArgs {
        query,
        max_results,
        include_domains,
        exclude_domains,
        days,
    }
}

fn parse_call_arguments(raw: &Value) -> ParsedSearchArgs {
    match raw {
        Value::String(text) => {
            let trimmed = text.trim();
            if trimmed.is_empty() {
                return ParsedSearchArgs::default();
            }
            if let Ok(parsed) = serde_json::from_str::<Value>(trimmed) {
                match parsed {
                    Value::Object(map) => return parse_call_object(&map),
                    Value::String(query) => {
                        return ParsedSearchArgs {
                            query: query.trim().to_string(),
                            ..Default::default()
                        };
                    }
                    _ => {}
                }
            }
            ParsedSearchArgs {
                query: trimmed.to_string(),
                ..Default::default()
            }
        }
        Value::Object(map) => parse_call_object(map),
        Value::Null => ParsedSearchArgs::default(),
        other => ParsedSearchArgs {
            query: other.to_string().trim().to_string(),
            ..Default::default()
        },
    }
}

fn make_search_call(id: String, raw_args: &Value) -> SearchCall {
    let parsed = parse_call_arguments(raw_args);
    SearchCall {
        id,
        query: parsed.query,
        max_results: parsed.max_results,
        include_domains: parsed.include_domains,
        exclude_domains: parsed.exclude_domains,
        days: parsed.days,
    }
}

fn call_arguments_value(call: &SearchCall) -> Value {
    let mut args = Map::new();
    args.insert("query".into(), json!(call.query));
    if let Some(max_results) = call.max_results {
        args.insert("max_results".into(), json!(max_results));
    }
    if !call.include_domains.is_empty() {
        args.insert("include_domains".into(), json!(call.include_domains));
    }
    if !call.exclude_domains.is_empty() {
        args.insert("exclude_domains".into(), json!(call.exclude_domains));
    }
    if let Some(days) = call.days {
        args.insert("days".into(), json!(days));
    }
    Value::Object(args)
}

fn call_id_of(value: &Value, fallback: String) -> String {
    value
        .get("call_id")
        .or_else(|| value.get("id"))
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
        .unwrap_or(fallback)
}

fn call_name_of(value: &Value) -> &str {
    value
        .pointer("/function/name")
        .or_else(|| value.get("name"))
        .and_then(Value::as_str)
        .unwrap_or("")
}

fn call_arguments_of(value: &Value) -> Value {
    value
        .pointer("/function/arguments")
        .or_else(|| value.get("arguments"))
        .or_else(|| value.get("input"))
        .cloned()
        .unwrap_or_else(|| json!("{}"))
}

/// Extract web-search tool calls from a client-protocol response.
/// Accepts built-in names, configured aliases, legacy `function_call`, content
/// blocks and Anthropic `server_tool_use` shapes.
/// Also returns whether the response contains other (client-side) tool calls.
pub fn extract_search_calls(
    protocol: Protocol,
    response: &Value,
    aliases: &[String],
) -> (Vec<SearchCall>, bool) {
    let mut calls = Vec::new();
    let mut other_tools = false;
    match protocol {
        Protocol::OpenAIChat => {
            let message = response.pointer("/choices/0/message").cloned().unwrap_or(Value::Null);
            if let Some(tool_calls) = message.get("tool_calls").and_then(Value::as_array) {
                for (index, call) in tool_calls.iter().enumerate() {
                    let name = call_name_of(call);
                    if !is_search_tool_name(name, aliases) {
                        other_tools = true;
                        continue;
                    }
                    let id = call_id_of(call, format!("call_ws_{index}"));
                    calls.push(make_search_call(id, &call_arguments_of(call)));
                }
            }
            if let Some(legacy) = message.get("function_call").filter(|v| v.is_object()) {
                let name = call_name_of(legacy);
                if is_search_tool_name(name, aliases) {
                    calls.push(make_search_call(
                        "call_ws_legacy".into(),
                        &call_arguments_of(legacy),
                    ));
                } else if !name.is_empty() {
                    other_tools = true;
                }
            }
            if let Some(blocks) = message.get("content").and_then(Value::as_array) {
                for (index, block) in blocks.iter().enumerate() {
                    let ty = block.get("type").and_then(Value::as_str).unwrap_or("");
                    if !matches!(ty, "tool_use" | "server_tool_use" | "function_call") {
                        continue;
                    }
                    let name = call_name_of(block);
                    if !is_search_tool_name(name, aliases) {
                        other_tools = true;
                        continue;
                    }
                    let id = call_id_of(block, format!("call_ws_block_{index}"));
                    calls.push(make_search_call(id, &call_arguments_of(block)));
                }
            }
        }
        Protocol::Anthropic => {
            if let Some(blocks) = response.get("content").and_then(Value::as_array) {
                for (index, block) in blocks.iter().enumerate() {
                    let ty = block.get("type").and_then(Value::as_str).unwrap_or("");
                    if !matches!(ty, "tool_use" | "server_tool_use") {
                        continue;
                    }
                    let name = call_name_of(block);
                    if !is_search_tool_name(name, aliases) {
                        other_tools = true;
                        continue;
                    }
                    let id = call_id_of(block, format!("toolu_ws_{index}"));
                    calls.push(make_search_call(id, &call_arguments_of(block)));
                }
            }
        }
        Protocol::OpenAIResponse => {
            if let Some(items) = response.get("output").and_then(Value::as_array) {
                for (index, item) in items.iter().enumerate() {
                    let ty = item.get("type").and_then(Value::as_str).unwrap_or("");
                    if !matches!(ty, "function_call" | "custom_tool_call") {
                        continue;
                    }
                    let name = call_name_of(item);
                    if !is_search_tool_name(name, aliases) {
                        other_tools = true;
                        continue;
                    }
                    let id = call_id_of(item, format!("call_ws_{index}"));
                    calls.push(make_search_call(id, &call_arguments_of(item)));
                }
            }
        }
    }
    (calls, other_tools)
}

/// Append the assistant tool calls and their unified-search results to the
/// client-protocol request body for the next model round.
pub fn append_search_round(
    protocol: Protocol,
    request_body: &mut Value,
    response: &Value,
    calls: &[SearchCall],
    result_texts: &[String],
) -> bool {
    if calls.len() != result_texts.len() {
        return false;
    }
    match protocol {
        Protocol::OpenAIChat => append_chat_round(request_body, response, calls, result_texts),
        Protocol::Anthropic => append_anthropic_round(request_body, response, calls, result_texts),
        Protocol::OpenAIResponse => append_responses_round(request_body, calls, result_texts),
    }
}

fn append_chat_round(
    request_body: &mut Value,
    response: &Value,
    calls: &[SearchCall],
    result_texts: &[String],
) -> bool {
    let Some(obj) = request_body.as_object_mut() else {
        return false;
    };
    let Some(messages) = obj.get_mut("messages").and_then(Value::as_array_mut) else {
        return false;
    };
    let tool_calls: Vec<Value> = calls
        .iter()
        .map(|call| {
            json!({
                "id": call.id,
                "type": "function",
                "function": {
                    "name": WEB_SEARCH_TOOL_NAME,
                    "arguments": call_arguments_value(call).to_string(),
                }
            })
        })
        .collect();
    let content = response
        .pointer("/choices/0/message/content")
        .cloned()
        .filter(|v| !v.is_null())
        .unwrap_or(Value::Null);
    messages.push(json!({
        "role": "assistant",
        "content": content,
        "tool_calls": tool_calls,
    }));
    for (call, text) in calls.iter().zip(result_texts) {
        messages.push(json!({
            "role": "tool",
            "tool_call_id": call.id,
            "content": text,
        }));
    }
    true
}

fn append_anthropic_round(
    request_body: &mut Value,
    response: &Value,
    calls: &[SearchCall],
    result_texts: &[String],
) -> bool {
    let Some(obj) = request_body.as_object_mut() else {
        return false;
    };
    let Some(messages) = obj.get_mut("messages").and_then(Value::as_array_mut) else {
        return false;
    };
    let mut assistant_blocks: Vec<Value> = response
        .get("content")
        .and_then(Value::as_array)
        .map(|blocks| {
            blocks
                .iter()
                .filter(|block| {
                    matches!(
                        block.get("type").and_then(Value::as_str),
                        Some("text") | Some("thinking")
                    )
                })
                .cloned()
                .collect()
        })
        .unwrap_or_default();
    for call in calls {
        assistant_blocks.push(json!({
            "type": "tool_use",
            "id": call.id,
            "name": WEB_SEARCH_TOOL_NAME,
            "input": call_arguments_value(call),
        }));
    }
    messages.push(json!({"role": "assistant", "content": assistant_blocks}));
    let tool_results: Vec<Value> = calls
        .iter()
        .zip(result_texts)
        .map(|(call, text)| {
            json!({
                "type": "tool_result",
                "tool_use_id": call.id,
                "content": text,
            })
        })
        .collect();
    messages.push(json!({"role": "user", "content": tool_results}));
    true
}

fn append_responses_round(
    request_body: &mut Value,
    calls: &[SearchCall],
    result_texts: &[String],
) -> bool {
    let Some(obj) = request_body.as_object_mut() else {
        return false;
    };
    let input = obj.entry("input".to_string()).or_insert_with(|| json!([]));
    if input.is_string() {
        let existing = input.take();
        *input = Value::Array(vec![json!({"role": "user", "content": existing})]);
    }
    let Some(items) = input.as_array_mut() else {
        return false;
    };
    for (call, text) in calls.iter().zip(result_texts) {
        items.push(json!({
            "type": "function_call",
            "call_id": call.id,
            "name": WEB_SEARCH_TOOL_NAME,
            "arguments": call_arguments_value(call).to_string(),
        }));
        items.push(json!({
            "type": "function_call_output",
            "call_id": call.id,
            "output": text,
        }));
    }
    true
}

pub fn format_results(query: &str, results: &[SearchResult], error: Option<&str>) -> String {
    if let Some(err) = error {
        return format!(
            "Unified web search failed for \"{query}\": {err}. Answer with the information you already have and mention that the search was unavailable if it matters."
        );
    }
    if results.is_empty() {
        return format!("Unified web search returned no results for \"{query}\".");
    }
    let mut out = format!(
        "Unified web search results for \"{query}\" (cite source URLs as markdown links):\n"
    );
    for (index, result) in results.iter().enumerate() {
        out.push_str(&format!(
            "{}. {}\nURL: {}\n",
            index + 1,
            if result.title.is_empty() {
                result.url.as_str()
            } else {
                result.title.as_str()
            },
            result.url
        ));
        if let Some(date) = result.published_date.as_deref() {
            out.push_str(&format!("Published: {date}\n"));
        }
        if !result.content.is_empty() {
            let snippet: String = result.content.chars().take(1200).collect();
            out.push_str(&format!("Snippet: {snippet}\n"));
        }
        out.push('\n');
        if out.len() > 9000 {
            break;
        }
    }
    out
}

/// Synthesize a client-protocol SSE stream for a buffered final response.
/// Search interception runs the upstream rounds without streaming, then emits
/// the final answer in the client's streaming format.
pub fn response_to_sse(protocol: Protocol, model: &str, response: &Value) -> Vec<u8> {
    let mut out = String::new();
    match protocol {
        Protocol::OpenAIChat => chat_response_to_sse(model, response, &mut out),
        Protocol::Anthropic => anthropic_response_to_sse(model, response, &mut out),
        Protocol::OpenAIResponse => responses_response_to_sse(model, response, &mut out),
    }
    out.into_bytes()
}

fn push_frame(out: &mut String, event: Option<&str>, value: &Value) {
    let frame = SseFrame {
        event: event.map(str::to_string),
        id: None,
        data: serde_json::to_string(value).unwrap_or_else(|_| "{}".into()),
    };
    out.push_str(&frame.encode());
}

fn push_done(out: &mut String) {
    out.push_str("data: [DONE]\n\n");
}

fn response_text(value: &Value) -> String {
    match value {
        Value::String(s) => s.clone(),
        Value::Array(parts) => parts
            .iter()
            .filter_map(|part| {
                part.get("text")
                    .or_else(|| part.get("content"))
                    .and_then(Value::as_str)
                    .map(str::to_string)
            })
            .collect::<Vec<_>>()
            .join(""),
        _ => String::new(),
    }
}

fn chat_response_to_sse(model: &str, response: &Value, out: &mut String) {
    let id = response
        .get("id")
        .and_then(Value::as_str)
        .unwrap_or("chatcmpl-search");
    let created = response
        .get("created")
        .and_then(Value::as_i64)
        .unwrap_or_else(|| chrono::Utc::now().timestamp());
    let model = response.get("model").and_then(Value::as_str).unwrap_or(model);
    let choice = response.pointer("/choices/0").cloned().unwrap_or(Value::Null);
    let message = choice.get("message").cloned().unwrap_or(Value::Null);
    let text = response_text(message.get("content").unwrap_or(&Value::Null));
    let tool_calls = message
        .get("tool_calls")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default();
    let finish_reason = choice
        .get("finish_reason")
        .and_then(Value::as_str)
        .unwrap_or(if tool_calls.is_empty() { "stop" } else { "tool_calls" });
    let chunk = |delta: Value, finish: Option<&str>| {
        json!({
            "id": id,
            "object": "chat.completion.chunk",
            "created": created,
            "model": model,
            "choices": [{"index": 0, "delta": delta, "finish_reason": finish}],
        })
    };
    push_frame(out, None, &chunk(json!({"role": "assistant", "content": ""}), None));
    if !text.is_empty() {
        push_frame(out, None, &chunk(json!({"content": text}), None));
    }
    for (index, call) in tool_calls.iter().enumerate() {
        push_frame(
            out,
            None,
            &chunk(
                json!({
                    "tool_calls": [{
                        "index": index,
                        "id": call.get("id").and_then(Value::as_str).unwrap_or(""),
                        "type": "function",
                        "function": {
                            "name": call.pointer("/function/name").and_then(Value::as_str).unwrap_or(""),
                            "arguments": call.pointer("/function/arguments").and_then(Value::as_str).unwrap_or("{}"),
                        }
                    }]
                }),
                None,
            ),
        );
    }
    push_frame(out, None, &chunk(json!({}), Some(finish_reason)));
    let usage = extract_usage_from_json(Protocol::OpenAIChat, response);
    push_frame(
        out,
        None,
        &json!({
            "id": id,
            "object": "chat.completion.chunk",
            "created": created,
            "model": model,
            "choices": [],
            "usage": {
                "prompt_tokens": usage.prompt_tokens,
                "completion_tokens": usage.completion_tokens,
                "total_tokens": usage.total_tokens,
                "prompt_tokens_details": {"cached_tokens": usage.cached_tokens}
            }
        }),
    );
    push_done(out);
}

fn anthropic_response_to_sse(model: &str, response: &Value, out: &mut String) {
    let id = response
        .get("id")
        .and_then(Value::as_str)
        .unwrap_or("msg_search");
    let model = response.get("model").and_then(Value::as_str).unwrap_or(model);
    let usage = extract_usage_from_json(Protocol::Anthropic, response);
    let input_tokens = (usage.prompt_tokens - usage.cached_tokens - usage.write_cached_tokens).max(0);
    push_frame(
        out,
        Some("message_start"),
        &json!({
            "type": "message_start",
            "message": {
                "id": id,
                "type": "message",
                "role": "assistant",
                "model": model,
                "content": [],
                "stop_reason": Value::Null,
                "stop_sequence": Value::Null,
                "usage": {
                    "input_tokens": input_tokens,
                    "output_tokens": 0,
                    "cache_read_input_tokens": usage.cached_tokens,
                    "cache_creation_input_tokens": usage.write_cached_tokens,
                }
            }
        }),
    );
    let blocks = response
        .get("content")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default();
    for (index, block) in blocks.iter().enumerate() {
        match block.get("type").and_then(Value::as_str).unwrap_or("") {
            "text" => {
                let text = block.get("text").and_then(Value::as_str).unwrap_or("");
                push_frame(
                    out,
                    Some("content_block_start"),
                    &json!({"type":"content_block_start","index":index,"content_block":{"type":"text","text":""}}),
                );
                if !text.is_empty() {
                    push_frame(
                        out,
                        Some("content_block_delta"),
                        &json!({"type":"content_block_delta","index":index,"delta":{"type":"text_delta","text":text}}),
                    );
                }
                push_frame(
                    out,
                    Some("content_block_stop"),
                    &json!({"type":"content_block_stop","index":index}),
                );
            }
            "thinking" => {
                let text = block.get("thinking").and_then(Value::as_str).unwrap_or("");
                push_frame(
                    out,
                    Some("content_block_start"),
                    &json!({"type":"content_block_start","index":index,"content_block":{"type":"thinking","thinking":""}}),
                );
                if !text.is_empty() {
                    push_frame(
                        out,
                        Some("content_block_delta"),
                        &json!({"type":"content_block_delta","index":index,"delta":{"type":"thinking_delta","thinking":text}}),
                    );
                }
                push_frame(
                    out,
                    Some("content_block_stop"),
                    &json!({"type":"content_block_stop","index":index}),
                );
            }
            "tool_use" => {
                let tool_id = block.get("id").and_then(Value::as_str).unwrap_or("");
                let name = block.get("name").and_then(Value::as_str).unwrap_or("");
                let input = block.get("input").cloned().unwrap_or_else(|| json!({}));
                let input_json = serde_json::to_string(&input).unwrap_or_else(|_| "{}".into());
                push_frame(
                    out,
                    Some("content_block_start"),
                    &json!({"type":"content_block_start","index":index,"content_block":{"type":"tool_use","id":tool_id,"name":name,"input":{}}}),
                );
                push_frame(
                    out,
                    Some("content_block_delta"),
                    &json!({"type":"content_block_delta","index":index,"delta":{"type":"input_json_delta","partial_json":input_json}}),
                );
                push_frame(
                    out,
                    Some("content_block_stop"),
                    &json!({"type":"content_block_stop","index":index}),
                );
            }
            _ => {}
        }
    }
    let stop_reason = response
        .get("stop_reason")
        .and_then(Value::as_str)
        .unwrap_or("end_turn");
    push_frame(
        out,
        Some("message_delta"),
        &json!({
            "type": "message_delta",
            "delta": {"stop_reason": stop_reason, "stop_sequence": Value::Null},
            "usage": {"output_tokens": usage.completion_tokens}
        }),
    );
    push_frame(
        out,
        Some("message_stop"),
        &json!({"type": "message_stop"}),
    );
}

fn responses_response_to_sse(model: &str, response: &Value, out: &mut String) {
    let id = response
        .get("id")
        .and_then(Value::as_str)
        .unwrap_or("resp_search");
    let created = response
        .get("created_at")
        .and_then(Value::as_i64)
        .unwrap_or_else(|| chrono::Utc::now().timestamp());
    let model = response.get("model").and_then(Value::as_str).unwrap_or(model);
    let mut seq = 0i64;
    let mut next_seq = || {
        let current = seq;
        seq += 1;
        current
    };
    push_frame(
        out,
        Some("response.created"),
        &json!({
            "type": "response.created",
            "sequence_number": next_seq(),
            "response": {
                "id": id,
                "object": "response",
                "created_at": created,
                "status": "in_progress",
                "model": model,
                "output": []
            }
        }),
    );
    let items = response
        .get("output")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default();
    for (output_index, item) in items.iter().enumerate() {
        match item.get("type").and_then(Value::as_str).unwrap_or("") {
            "message" => {
                let item_id = item
                    .get("id")
                    .and_then(Value::as_str)
                    .unwrap_or("msg_search");
                let text = response_text(item.get("content").unwrap_or(&Value::Null));
                push_frame(
                    out,
                    Some("response.output_item.added"),
                    &json!({
                        "type": "response.output_item.added",
                        "sequence_number": next_seq(),
                        "output_index": output_index,
                        "item": {"id": item_id, "type": "message", "role": "assistant", "status": "in_progress", "content": []}
                    }),
                );
                push_frame(
                    out,
                    Some("response.content_part.added"),
                    &json!({
                        "type": "response.content_part.added",
                        "sequence_number": next_seq(),
                        "item_id": item_id,
                        "output_index": output_index,
                        "content_index": 0,
                        "part": {"type": "output_text", "text": "", "annotations": []}
                    }),
                );
                if !text.is_empty() {
                    push_frame(
                        out,
                        Some("response.output_text.delta"),
                        &json!({
                            "type": "response.output_text.delta",
                            "sequence_number": next_seq(),
                            "item_id": item_id,
                            "output_index": output_index,
                            "content_index": 0,
                            "delta": text
                        }),
                    );
                }
                push_frame(
                    out,
                    Some("response.output_text.done"),
                    &json!({
                        "type": "response.output_text.done",
                        "sequence_number": next_seq(),
                        "item_id": item_id,
                        "output_index": output_index,
                        "content_index": 0,
                        "text": text
                    }),
                );
                push_frame(
                    out,
                    Some("response.content_part.done"),
                    &json!({
                        "type": "response.content_part.done",
                        "sequence_number": next_seq(),
                        "item_id": item_id,
                        "output_index": output_index,
                        "content_index": 0,
                        "part": {"type": "output_text", "text": text, "annotations": []}
                    }),
                );
                push_frame(
                    out,
                    Some("response.output_item.done"),
                    &json!({
                        "type": "response.output_item.done",
                        "sequence_number": next_seq(),
                        "output_index": output_index,
                        "item": {
                            "id": item_id,
                            "type": "message",
                            "role": "assistant",
                            "status": "completed",
                            "content": [{"type": "output_text", "text": text, "annotations": []}]
                        }
                    }),
                );
            }
            "function_call" => {
                let item_id = item.get("id").and_then(Value::as_str).unwrap_or("fc_search");
                let call_id = item
                    .get("call_id")
                    .or_else(|| item.get("id"))
                    .and_then(Value::as_str)
                    .unwrap_or("");
                let name = item.get("name").and_then(Value::as_str).unwrap_or("");
                let arguments = item.get("arguments").and_then(Value::as_str).unwrap_or("{}");
                push_frame(
                    out,
                    Some("response.output_item.added"),
                    &json!({
                        "type": "response.output_item.added",
                        "sequence_number": next_seq(),
                        "output_index": output_index,
                        "item": {
                            "id": item_id,
                            "type": "function_call",
                            "status": "in_progress",
                            "call_id": call_id,
                            "name": name,
                            "arguments": ""
                        }
                    }),
                );
                push_frame(
                    out,
                    Some("response.function_call_arguments.delta"),
                    &json!({
                        "type": "response.function_call_arguments.delta",
                        "sequence_number": next_seq(),
                        "item_id": item_id,
                        "output_index": output_index,
                        "delta": arguments
                    }),
                );
                push_frame(
                    out,
                    Some("response.function_call_arguments.done"),
                    &json!({
                        "type": "response.function_call_arguments.done",
                        "sequence_number": next_seq(),
                        "item_id": item_id,
                        "output_index": output_index,
                        "arguments": arguments
                    }),
                );
                push_frame(
                    out,
                    Some("response.output_item.done"),
                    &json!({
                        "type": "response.output_item.done",
                        "sequence_number": next_seq(),
                        "output_index": output_index,
                        "item": {
                            "id": item_id,
                            "type": "function_call",
                            "status": "completed",
                            "call_id": call_id,
                            "name": name,
                            "arguments": arguments
                        }
                    }),
                );
            }
            _ => {}
        }
    }
    let usage = extract_usage_from_json(Protocol::OpenAIResponse, response);
    let status = response
        .get("status")
        .and_then(Value::as_str)
        .unwrap_or("completed");
    let final_response = json!({
        "id": id,
        "object": "response",
        "created_at": created,
        "status": status,
        "model": model,
        "output": items,
        "usage": {
            "input_tokens": usage.prompt_tokens,
            "output_tokens": usage.completion_tokens,
            "total_tokens": usage.total_tokens,
            "input_tokens_details": {"cached_tokens": usage.cached_tokens},
            "output_tokens_details": {"reasoning_tokens": 0}
        }
    });
    let event = if status == "incomplete" {
        "response.incomplete"
    } else {
        "response.completed"
    };
    push_frame(
        out,
        Some(event),
        &json!({
            "type": event,
            "sequence_number": next_seq(),
            "response": final_response
        }),
    );
}

#[cfg(test)]
mod tests {
    use super::*;

    fn test_aliases() -> Vec<String> {
        crate::search::split_keys(crate::settings::DEFAULT_SEARCH_API_TOOL_ALIASES)
    }

    #[test]
    fn prepares_native_search_tools_for_each_protocol() {
        let aliases = test_aliases();
        let mut anthropic = json!({
            "model": "m",
            "messages": [],
            "tools": [{"type": "web_search_20250305", "name": "web_search", "max_uses": 3}]
        });
        assert!(prepare_request(Protocol::Anthropic, &mut anthropic, &aliases));
        assert_eq!(anthropic["tools"][0]["name"], WEB_SEARCH_TOOL_NAME);
        assert!(anthropic["tools"][0].get("input_schema").is_some());
        assert!(anthropic["tools"][0].get("type").is_none());

        let mut responses = json!({
            "model": "m",
            "input": "hi",
            "include": ["web_search_call.action.sources", "message.output_text.logprobs"],
            "tools": [{"type": "web_search_preview"}, {"type": "function", "name": "other", "parameters": {}}]
        });
        assert!(prepare_request(Protocol::OpenAIResponse, &mut responses, &aliases));
        assert_eq!(responses["tools"][0]["name"], WEB_SEARCH_TOOL_NAME);
        assert_eq!(responses["tools"][0]["type"], "function");
        assert_eq!(responses["tools"][1]["name"], "other");
        assert_eq!(responses["include"].as_array().map(Vec::len), Some(1));

        let mut chat = json!({
            "model": "m",
            "messages": [],
            "web_search_options": {"search_context_size": "medium"},
            "tools": [{"type": "web_search"}, {"type": "function", "function": {"name": "search_web"}}]
        });
        assert!(prepare_request(Protocol::OpenAIChat, &mut chat, &aliases));
        assert!(chat.get("web_search_options").is_none());
        assert_eq!(chat["tools"][0]["function"]["name"], WEB_SEARCH_TOOL_NAME);
        assert_eq!(chat["tools"].as_array().map(Vec::len), Some(1));

        let mut gemini_shape = json!({
            "model": "m",
            "messages": [],
            "tools": [{"google_search": {}}, {"googleSearch": {}}]
        });
        assert!(prepare_request(Protocol::OpenAIChat, &mut gemini_shape, &aliases));
        assert_eq!(gemini_shape["tools"].as_array().map(Vec::len), Some(1));
    }

    #[test]
    fn extracts_and_appends_search_rounds() {
        let aliases = test_aliases();
        let mut chat_req = json!({"model":"m","messages":[{"role":"user","content":"news"}]});
        let chat_resp = json!({
            "choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{
                "id":"call_1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"today news\"}"}
            }]}}]
        });
        let (calls, other) = extract_search_calls(Protocol::OpenAIChat, &chat_resp, &aliases);
        assert!(!other);
        assert_eq!(calls.len(), 1);
        assert_eq!(calls[0].query, "today news");
        assert!(append_search_round(
            Protocol::OpenAIChat,
            &mut chat_req,
            &chat_resp,
            &calls,
            &["results".into()]
        ));
        assert_eq!(chat_req["messages"][1]["tool_calls"][0]["id"], "call_1");
        assert_eq!(chat_req["messages"][2]["role"], "tool");

        let mut anthropic_req = json!({"model":"m","messages":[{"role":"user","content":"news"}]});
        let anthropic_resp = json!({
            "content":[{"type":"text","text":"checking"},{"type":"tool_use","id":"toolu_1","name":"web_search","input":{"query":"today"}}]
        });
        let (calls, other) = extract_search_calls(Protocol::Anthropic, &anthropic_resp, &aliases);
        assert!(!other);
        assert_eq!(calls[0].id, "toolu_1");
        assert!(append_search_round(
            Protocol::Anthropic,
            &mut anthropic_req,
            &anthropic_resp,
            &calls,
            &["results".into()]
        ));
        assert_eq!(anthropic_req["messages"][1]["content"][1]["type"], "tool_use");
        assert_eq!(anthropic_req["messages"][2]["content"][0]["type"], "tool_result");

        let mut resp_req = json!({"model":"m","input":"news"});
        let resp = json!({
            "output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"web_search","arguments":"{\"query\":\"today\"}"}]
        });
        let (calls, other) = extract_search_calls(Protocol::OpenAIResponse, &resp, &aliases);
        assert!(!other);
        assert!(append_search_round(
            Protocol::OpenAIResponse,
            &mut resp_req,
            &resp,
            &calls,
            &["results".into()]
        ));
        let items = resp_req["input"].as_array().cloned().unwrap_or_default();
        let len = items.len();
        assert_eq!(items[len - 2]["type"], "function_call");
        assert_eq!(items[len - 1]["type"], "function_call_output");
    }

    #[test]
    fn supports_weird_search_formats_and_history() {
        let aliases = test_aliases();
        // Plain string arguments, legacy function_call and alias names.
        let legacy_resp = json!({
            "choices": [{"message": {
                "role": "assistant",
                "content": null,
                "function_call": {"name": "web-search", "arguments": "latest ai news"}
            }}]
        });
        let (calls, other) = extract_search_calls(Protocol::OpenAIChat, &legacy_resp, &aliases);
        assert!(!other);
        assert_eq!(calls.len(), 1);
        assert_eq!(calls[0].query, "latest ai news");

        // Anthropic server_tool_use history + web_search_tool_result normalize to
        // regular tool_use/tool_result blocks and preserve domain filters.
        let mut anthropic = json!({
            "model": "m",
            "messages": [
                {"role": "user", "content": "old news"},
                {"role": "assistant", "content": [
                    {"type": "server_tool_use", "id": "srv_1", "name": "web_search", "input": {"query": "old", "allowed_domains": ["a.com"]}},
                    {"type": "web_search_tool_result", "tool_use_id": "srv_1", "content": [
                        {"type": "web_search_result", "title": "A", "url": "https://a.com"}
                    ]}
                ]}
            ],
            "tools": [{"type": "web_search_20260209", "name": "web_search"}]
        });
        assert!(prepare_request(Protocol::Anthropic, &mut anthropic, &aliases));
        assert_eq!(anthropic["messages"][1]["content"][0]["type"], "tool_use");
        assert_eq!(anthropic["messages"][1]["content"][1]["type"], "tool_result");
        assert_eq!(anthropic["messages"][1]["content"][1]["content"], "Web search results:\nA (https://a.com)");

        // Anthropic tool call with alias + filter arguments.
        let resp = json!({
            "content": [{"type": "server_tool_use", "id": "srv_2", "name": "web-search", "input": {
                "searchQuery": "news", "allowed_domains": "a.com,b.com", "time_range": "week"
            }}]
        });
        let (calls, other) = extract_search_calls(Protocol::Anthropic, &resp, &aliases);
        assert!(!other);
        assert_eq!(calls[0].query, "news");
        assert_eq!(calls[0].include_domains, vec!["a.com", "b.com"]);
        assert_eq!(calls[0].days, Some(7));
    }

    #[test]
    fn synthesizes_sse_for_all_protocols() {
        let chat = json!({
            "id":"chatcmpl-1","model":"m","choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],
            "usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}
        });
        let sse = String::from_utf8(response_to_sse(Protocol::OpenAIChat, "m", &chat)).unwrap_or_default();
        assert!(sse.contains("chat.completion.chunk"));
        assert!(sse.contains("hello"));
        assert!(sse.contains("[DONE]"));

        let anthropic = json!({
            "id":"msg_1","model":"m","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn",
            "usage":{"input_tokens":3,"output_tokens":2}
        });
        let sse = String::from_utf8(response_to_sse(Protocol::Anthropic, "m", &anthropic)).unwrap_or_default();
        assert!(sse.contains("event: message_start"));
        assert!(sse.contains("content_block_delta"));
        assert!(sse.contains("message_stop"));

        let responses = json!({
            "id":"resp_1","model":"m","status":"completed",
            "output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello"}]}],
            "usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}
        });
        let sse = String::from_utf8(response_to_sse(Protocol::OpenAIResponse, "m", &responses)).unwrap_or_default();
        assert!(sse.contains("response.output_text.delta"));
        assert!(sse.contains("response.completed"));
    }
}
