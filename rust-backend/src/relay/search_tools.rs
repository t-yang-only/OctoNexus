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
            }
        },
        "required": ["query"]
    })
}

fn is_native_search_type(ty: &str) -> bool {
    let lower = ty.trim().to_ascii_lowercase();
    lower == "web_search"
        || lower.starts_with("web_search_")
        || lower == "web_search_preview"
        || lower.starts_with("web_search_preview_")
        || lower == "google_search"
        || lower == "google_search_retrieval"
}

fn is_web_search_function_tool(tool: &Value) -> bool {
    tool.get("name").and_then(Value::as_str) == Some(WEB_SEARCH_TOOL_NAME)
        || tool
            .pointer("/function/name")
            .and_then(Value::as_str)
            == Some(WEB_SEARCH_TOOL_NAME)
}

/// Cheap pre-check so ordinary requests never clone their body for search handling.
pub fn has_native_search_request(protocol: Protocol, body: &Value) -> bool {
    let _ = protocol;
    if body
        .get("web_search_options")
        .map(|v| !v.is_null())
        .unwrap_or(false)
    {
        return true;
    }
    body.get("tools")
        .and_then(Value::as_array)
        .map(|tools| {
            tools.iter().any(|tool| {
                let ty = tool.get("type").and_then(Value::as_str).unwrap_or("");
                is_native_search_type(ty)
            })
        })
        .unwrap_or(false)
}

/// Replace native web-search tools/options with the unified local function tool.
/// Returns true when a native search request was found and rewritten.
pub fn prepare_request(protocol: Protocol, body: &mut Value) -> bool {
    let Some(obj) = body.as_object_mut() else {
        return false;
    };
    match protocol {
        Protocol::Anthropic => prepare_anthropic(obj),
        Protocol::OpenAIResponse => prepare_responses(obj),
        Protocol::OpenAIChat => prepare_chat(obj),
    }
}

fn prepare_anthropic(obj: &mut Map<String, Value>) -> bool {
    let mut found = false;
    let mut kept: Vec<Value> = Vec::new();
    if let Some(tools) = obj.get_mut("tools").and_then(Value::as_array_mut) {
        for tool in tools.drain(..) {
            let ty = tool.get("type").and_then(Value::as_str).unwrap_or("");
            if is_native_search_type(ty) {
                found = true;
                continue;
            }
            kept.push(tool);
        }
    }
    if !found {
        return false;
    }
    let had_web_search = kept.iter().any(is_web_search_function_tool);
    if !had_web_search {
        kept.insert(
            0,
            json!({
                "name": WEB_SEARCH_TOOL_NAME,
                "description": tool_description(),
                "input_schema": tool_parameters(),
            }),
        );
    }
    obj.insert("tools".into(), Value::Array(kept));
    relax_search_tool_choice(obj, Protocol::Anthropic);
    true
}

fn prepare_responses(obj: &mut Map<String, Value>) -> bool {
    let mut found = obj.remove("web_search_options").is_some();
    let mut kept: Vec<Value> = Vec::new();
    if let Some(tools) = obj.get_mut("tools").and_then(Value::as_array_mut) {
        for tool in tools.drain(..) {
            let ty = tool.get("type").and_then(Value::as_str).unwrap_or("");
            if is_native_search_type(ty) {
                found = true;
                continue;
            }
            kept.push(tool);
        }
    }
    if !found {
        return false;
    }
    let had_web_search = kept.iter().any(is_web_search_function_tool);
    if !had_web_search {
        kept.insert(
            0,
            json!({
                "type": "function",
                "name": WEB_SEARCH_TOOL_NAME,
                "description": tool_description(),
                "parameters": tool_parameters(),
            }),
        );
    }
    obj.insert("tools".into(), Value::Array(kept));
    relax_search_tool_choice(obj, Protocol::OpenAIResponse);
    true
}

fn prepare_chat(obj: &mut Map<String, Value>) -> bool {
    let mut found = obj.remove("web_search_options").is_some();
    let mut kept: Vec<Value> = Vec::new();
    if let Some(tools) = obj.get_mut("tools").and_then(Value::as_array_mut) {
        for tool in tools.drain(..) {
            let ty = tool.get("type").and_then(Value::as_str).unwrap_or("");
            if is_native_search_type(ty) {
                found = true;
                continue;
            }
            kept.push(tool);
        }
    }
    if !found {
        return false;
    }
    let had_web_search = kept.iter().any(is_web_search_function_tool);
    if !had_web_search {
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
    }
    obj.insert("tools".into(), Value::Array(kept));
    relax_search_tool_choice(obj, Protocol::OpenAIChat);
    true
}

fn relax_search_tool_choice(obj: &mut Map<String, Value>, protocol: Protocol) {
    let Some(choice) = obj.get("tool_choice").cloned() else {
        return;
    };
    let forced_search = match protocol {
        Protocol::Anthropic => {
            let ty = choice.get("type").and_then(Value::as_str).unwrap_or("");
            ty == "any"
                || (ty == "tool"
                    && choice.get("name").and_then(Value::as_str) == Some(WEB_SEARCH_TOOL_NAME))
        }
        _ => {
            choice.as_str() == Some("required")
                || choice
                    .get("name")
                    .and_then(Value::as_str)
                    == Some(WEB_SEARCH_TOOL_NAME)
                || choice
                    .pointer("/function/name")
                    .and_then(Value::as_str)
                    == Some(WEB_SEARCH_TOOL_NAME)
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

#[derive(Debug, Clone)]
pub struct SearchCall {
    pub id: String,
    pub query: String,
    pub max_results: Option<usize>,
}

fn parse_call_arguments(raw: &Value) -> (String, Option<usize>) {
    let parsed: Value = match raw {
        Value::String(text) => serde_json::from_str(text).unwrap_or(Value::Null),
        other => other.clone(),
    };
    let query = parsed
        .get("query")
        .or_else(|| parsed.get("q"))
        .or_else(|| parsed.get("input"))
        .or_else(|| parsed.get("search_query"))
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim()
        .to_string();
    let max_results = parsed
        .get("max_results")
        .or_else(|| parsed.get("maxResults"))
        .or_else(|| parsed.get("count"))
        .and_then(|v| {
            v.as_u64()
                .and_then(|n| usize::try_from(n).ok())
                .or_else(|| v.as_str().and_then(|s| s.trim().parse::<usize>().ok()))
        })
        .map(|n| n.clamp(1, 20));
    (query, max_results)
}

/// Extract `web_search` tool calls from a client-protocol response.
/// Also returns whether the response contains other (client-side) tool calls.
pub fn extract_search_calls(protocol: Protocol, response: &Value) -> (Vec<SearchCall>, bool) {
    let mut calls = Vec::new();
    let mut other_tools = false;
    match protocol {
        Protocol::OpenAIChat => {
            if let Some(tool_calls) = response
                .pointer("/choices/0/message/tool_calls")
                .and_then(Value::as_array)
            {
                for (index, call) in tool_calls.iter().enumerate() {
                    let name = call
                        .pointer("/function/name")
                        .and_then(Value::as_str)
                        .unwrap_or("");
                    if name != WEB_SEARCH_TOOL_NAME {
                        other_tools = true;
                        continue;
                    }
                    let id = call
                        .get("id")
                        .and_then(Value::as_str)
                        .filter(|s| !s.is_empty())
                        .map(str::to_string)
                        .unwrap_or_else(|| format!("call_ws_{index}"));
                    let raw_args = call
                        .pointer("/function/arguments")
                        .cloned()
                        .unwrap_or_else(|| json!("{}"));
                    let (query, max_results) = parse_call_arguments(&raw_args);
                    calls.push(SearchCall {
                        id,
                        query,
                        max_results,
                    });
                }
            }
        }
        Protocol::Anthropic => {
            if let Some(blocks) = response.get("content").and_then(Value::as_array) {
                for (index, block) in blocks.iter().enumerate() {
                    if block.get("type").and_then(Value::as_str) != Some("tool_use") {
                        continue;
                    }
                    let name = block.get("name").and_then(Value::as_str).unwrap_or("");
                    if name != WEB_SEARCH_TOOL_NAME {
                        other_tools = true;
                        continue;
                    }
                    let id = block
                        .get("id")
                        .and_then(Value::as_str)
                        .filter(|s| !s.is_empty())
                        .map(str::to_string)
                        .unwrap_or_else(|| format!("toolu_ws_{index}"));
                    let raw_args = block.get("input").cloned().unwrap_or_else(|| json!({}));
                    let (query, max_results) = parse_call_arguments(&raw_args);
                    calls.push(SearchCall {
                        id,
                        query,
                        max_results,
                    });
                }
            }
        }
        Protocol::OpenAIResponse => {
            if let Some(items) = response.get("output").and_then(Value::as_array) {
                for (index, item) in items.iter().enumerate() {
                    if item.get("type").and_then(Value::as_str) != Some("function_call") {
                        continue;
                    }
                    let name = item.get("name").and_then(Value::as_str).unwrap_or("");
                    if name != WEB_SEARCH_TOOL_NAME {
                        other_tools = true;
                        continue;
                    }
                    let id = item
                        .get("call_id")
                        .or_else(|| item.get("id"))
                        .and_then(Value::as_str)
                        .filter(|s| !s.is_empty())
                        .map(str::to_string)
                        .unwrap_or_else(|| format!("call_ws_{index}"));
                    let raw_args = item.get("arguments").cloned().unwrap_or_else(|| json!("{}"));
                    let (query, max_results) = parse_call_arguments(&raw_args);
                    calls.push(SearchCall {
                        id,
                        query,
                        max_results,
                    });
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
        Protocol::OpenAIChat => append_chat_round(request_body, calls, result_texts),
        Protocol::Anthropic => append_anthropic_round(request_body, response, calls, result_texts),
        Protocol::OpenAIResponse => append_responses_round(request_body, calls, result_texts),
    }
}

fn append_chat_round(
    request_body: &mut Value,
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
            let mut args = Map::new();
            args.insert("query".into(), json!(call.query));
            if let Some(max_results) = call.max_results {
                args.insert("max_results".into(), json!(max_results));
            }
            json!({
                "id": call.id,
                "type": "function",
                "function": {
                    "name": WEB_SEARCH_TOOL_NAME,
                    "arguments": Value::Object(args).to_string(),
                }
            })
        })
        .collect();
    messages.push(json!({
        "role": "assistant",
        "content": Value::Null,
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
    let call_ids: std::collections::HashSet<&str> = calls.iter().map(|call| call.id.as_str()).collect();
    let mut assistant_blocks: Vec<Value> = response
        .get("content")
        .and_then(Value::as_array)
        .map(|blocks| {
            blocks
                .iter()
                .filter(|block| {
                    match block.get("type").and_then(Value::as_str) {
                        Some("text") | Some("thinking") => true,
                        Some("tool_use") => block
                            .get("id")
                            .and_then(Value::as_str)
                            .map(|id| call_ids.contains(id))
                            .unwrap_or(false),
                        _ => false,
                    }
                })
                .cloned()
                .collect()
        })
        .unwrap_or_default();
    if assistant_blocks.is_empty() {
        assistant_blocks = calls
            .iter()
            .map(|call| {
                let mut input = Map::new();
                input.insert("query".into(), json!(call.query));
                if let Some(max_results) = call.max_results {
                    input.insert("max_results".into(), json!(max_results));
                }
                json!({
                    "type": "tool_use",
                    "id": call.id,
                    "name": WEB_SEARCH_TOOL_NAME,
                    "input": Value::Object(input),
                })
            })
            .collect();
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
        let mut args = Map::new();
        args.insert("query".into(), json!(call.query));
        if let Some(max_results) = call.max_results {
            args.insert("max_results".into(), json!(max_results));
        }
        items.push(json!({
            "type": "function_call",
            "call_id": call.id,
            "name": WEB_SEARCH_TOOL_NAME,
            "arguments": Value::Object(args).to_string(),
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

    #[test]
    fn prepares_native_search_tools_for_each_protocol() {
        let mut anthropic = json!({
            "model": "m",
            "messages": [],
            "tools": [{"type": "web_search_20250305", "name": "web_search", "max_uses": 3}]
        });
        assert!(prepare_request(Protocol::Anthropic, &mut anthropic));
        assert_eq!(anthropic["tools"][0]["name"], WEB_SEARCH_TOOL_NAME);
        assert!(anthropic["tools"][0].get("input_schema").is_some());
        assert!(anthropic["tools"][0].get("type").is_none());

        let mut responses = json!({
            "model": "m",
            "input": "hi",
            "tools": [{"type": "web_search_preview"}, {"type": "function", "name": "other", "parameters": {}}]
        });
        assert!(prepare_request(Protocol::OpenAIResponse, &mut responses));
        assert_eq!(responses["tools"][0]["name"], WEB_SEARCH_TOOL_NAME);
        assert_eq!(responses["tools"][0]["type"], "function");
        assert_eq!(responses["tools"][1]["name"], "other");

        let mut chat = json!({
            "model": "m",
            "messages": [],
            "web_search_options": {"search_context_size": "medium"},
            "tools": [{"type": "web_search"}]
        });
        assert!(prepare_request(Protocol::OpenAIChat, &mut chat));
        assert!(chat.get("web_search_options").is_none());
        assert_eq!(chat["tools"][0]["function"]["name"], WEB_SEARCH_TOOL_NAME);
    }

    #[test]
    fn extracts_and_appends_search_rounds() {
        let mut chat_req = json!({"model":"m","messages":[{"role":"user","content":"news"}]});
        let chat_resp = json!({
            "choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{
                "id":"call_1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"today news\"}"}
            }]}}]
        });
        let (calls, other) = extract_search_calls(Protocol::OpenAIChat, &chat_resp);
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
        let (calls, other) = extract_search_calls(Protocol::Anthropic, &anthropic_resp);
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
        let (calls, other) = extract_search_calls(Protocol::OpenAIResponse, &resp);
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
