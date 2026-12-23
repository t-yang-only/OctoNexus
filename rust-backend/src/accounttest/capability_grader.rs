//! Local Cockpit Tools strict grader port (`pelicanScoring.ts` + `strictJson.ts`).

use std::sync::LazyLock;

use regex::Regex;
use serde_json::Value;

use super::capability_catalog::is_manual_case;
use super::capability_types::{
    CapabilityCatalogCase, CapabilityRule, CapabilityScore, CapabilityScoreCheck,
};

pub const GRADING_MAX_CHARS: usize = 64 * 1024;

static CODE_FENCE: LazyLock<Option<Regex>> =
    LazyLock::new(|| Regex::new(r"(?is)^```(?:json)?\s*\n?([\s\S]*?)\n?```$").ok());
static BULLET_LINE: LazyLock<Option<Regex>> =
    LazyLock::new(|| Regex::new(r"(?m)^[ \t]*\*[^*\r\n][^\r\n]*\r?$|^[ \t]*-[^\r\n]*\r?$").ok());
static CHOICE_ANSWER: LazyLock<Option<Regex>> =
    LazyLock::new(|| Regex::new(r"(?im)^Answer:[ \t]*([A-F])[ \t]*\r?$").ok());
static BOLD_INTEGER: LazyLock<Option<Regex>> =
    LazyLock::new(|| Regex::new(r"\*\*([0-9]{1,6})\*\*\s*[.!]?\s*$").ok());

#[derive(Clone, Debug, PartialEq)]
enum JVal {
    Null,
    Bool(bool),
    Num(f64),
    Str(String),
    Arr(Vec<JVal>),
    Obj(Vec<(String, JVal)>),
}

impl JVal {
    fn from_json(value: &Value) -> Self {
        match value {
            Value::Null => JVal::Null,
            Value::Bool(b) => JVal::Bool(*b),
            Value::Number(n) => JVal::Num(n.as_f64().unwrap_or_default()),
            Value::String(s) => JVal::Str(s.clone()),
            Value::Array(items) => JVal::Arr(items.iter().map(Self::from_json).collect()),
            Value::Object(map) => JVal::Obj(
                map.iter()
                    .map(|(key, value)| (key.clone(), Self::from_json(value)))
                    .collect(),
            ),
        }
    }
}

struct StrictParser<'a> {
    text: &'a str,
    bytes: &'a [u8],
    offset: usize,
}

impl<'a> StrictParser<'a> {
    fn new(text: &'a str) -> Self {
        Self {
            text,
            bytes: text.as_bytes(),
            offset: 0,
        }
    }

    fn skip_ws(&mut self) {
        while self.offset < self.bytes.len()
            && matches!(self.bytes[self.offset], b'\t' | b'\n' | b'\r' | b' ')
        {
            self.offset += 1;
        }
    }

    fn parse_string(&mut self) -> Result<String, ()> {
        if self.offset >= self.bytes.len() || self.bytes[self.offset] != b'"' {
            return Err(());
        }
        let start = self.offset;
        self.offset += 1;
        while self.offset < self.bytes.len() {
            let ch = self.bytes[self.offset];
            self.offset += 1;
            if ch == b'\\' {
                if self.offset >= self.bytes.len() {
                    return Err(());
                }
                self.offset += 1;
            } else if ch == b'"' {
                let raw = &self.text[start..self.offset];
                return serde_json::from_str::<String>(raw).map_err(|_| ());
            }
        }
        Err(())
    }

    fn parse_value(&mut self, depth: usize) -> Result<JVal, ()> {
        if depth > 64 {
            return Err(());
        }
        self.skip_ws();
        if self.offset >= self.bytes.len() {
            return Err(());
        }
        match self.bytes[self.offset] {
            b'"' => self.parse_string().map(JVal::Str),
            b'{' | b'[' => {
                let object = self.bytes[self.offset] == b'{';
                let close = if object { b'}' } else { b']' };
                self.offset += 1;
                self.skip_ws();
                let mut items: Vec<JVal> = Vec::new();
                let mut result: Vec<(String, JVal)> = Vec::new();
                let mut keys: Vec<String> = Vec::new();
                if self.offset < self.bytes.len() && self.bytes[self.offset] == close {
                    self.offset += 1;
                    return Ok(if object { JVal::Obj(result) } else { JVal::Arr(items) });
                }
                while self.offset < self.bytes.len() {
                    self.skip_ws();
                    let mut key = String::new();
                    if object {
                        key = self.parse_string()?;
                        if keys.iter().any(|existing| existing == &key) {
                            return Err(());
                        }
                        keys.push(key.clone());
                        self.skip_ws();
                        if self.offset >= self.bytes.len() || self.bytes[self.offset] != b':' {
                            return Err(());
                        }
                        self.offset += 1;
                    }
                    let value = self.parse_value(depth + 1)?;
                    if object {
                        result.push((key, value));
                    } else {
                        items.push(value);
                    }
                    self.skip_ws();
                    if self.offset >= self.bytes.len() {
                        return Err(());
                    }
                    let delimiter = self.bytes[self.offset];
                    self.offset += 1;
                    if delimiter == close {
                        return Ok(if object { JVal::Obj(result) } else { JVal::Arr(items) });
                    }
                    if delimiter != b',' {
                        return Err(());
                    }
                }
                Err(())
            }
            b't' => self.consume_literal("true").map(|_| JVal::Bool(true)),
            b'f' => self.consume_literal("false").map(|_| JVal::Bool(false)),
            b'n' => self.consume_literal("null").map(|_| JVal::Null),
            _ => self.parse_number(),
        }
    }

    fn consume_literal(&mut self, literal: &str) -> Result<(), ()> {
        if self.text[self.offset..].starts_with(literal) {
            self.offset += literal.len();
            Ok(())
        } else {
            Err(())
        }
    }

    fn parse_number(&mut self) -> Result<JVal, ()> {
        let rest = &self.text[self.offset..];
        let length = json_number_prefix_len(rest);
        if length == 0 {
            return Err(());
        }
        let token = &rest[..length];
        self.offset += length;
        let parsed = token.parse::<f64>().map_err(|_| ())?;
        if !parsed.is_finite() {
            return Err(());
        }
        if canonical_decimal(token) != canonical_decimal(&js_number_string(parsed)) {
            return Err(());
        }
        Ok(JVal::Num(parsed))
    }
}

fn json_number_prefix_len(text: &str) -> usize {
    let bytes = text.as_bytes();
    let mut i = 0;
    if i < bytes.len() && bytes[i] == b'-' {
        i += 1;
    }
    if i >= bytes.len() {
        return 0;
    }
    if bytes[i] == b'0' {
        i += 1;
    } else if (b'1'..=b'9').contains(&bytes[i]) {
        while i < bytes.len() && bytes[i].is_ascii_digit() {
            i += 1;
        }
    } else {
        return 0;
    }
    if i < bytes.len() && bytes[i] == b'.' {
        let mut j = i + 1;
        while j < bytes.len() && bytes[j].is_ascii_digit() {
            j += 1;
        }
        if j == i + 1 {
            return 0;
        }
        i = j;
    }
    if i < bytes.len() && (bytes[i] == b'e' || bytes[i] == b'E') {
        let mut j = i + 1;
        if j < bytes.len() && (bytes[j] == b'+' || bytes[j] == b'-') {
            j += 1;
        }
        let start = j;
        while j < bytes.len() && bytes[j].is_ascii_digit() {
            j += 1;
        }
        if j == start {
            return 0;
        }
        i = j;
    }
    i
}

fn js_number_string(value: f64) -> String {
    if value == 0.0 {
        return "0".into();
    }
    let abs = value.abs();
    if (1e-6..1e21).contains(&abs) {
        return value.to_string();
    }
    let scientific = format!("{value:e}");
    if let Some((mantissa, exponent)) = scientific.split_once('e') {
        if let Ok(parsed) = exponent.parse::<i32>() {
            return format!("{mantissa}e{}{}", if parsed >= 0 { "+" } else { "" }, parsed);
        }
    }
    scientific
}

fn js_trim(value: &str) -> &str {
    value.trim_matches(|c: char| c.is_whitespace() || c == '\u{feff}')
}

fn canonical_decimal(token: &str) -> String {
    let lower = token.to_ascii_lowercase();
    let (coefficient, exponent) = match lower.split_once('e') {
        Some((coefficient, exponent)) => (coefficient, exponent),
        None => (lower.as_str(), "0"),
    };
    let negative = coefficient.starts_with('-');
    let coefficient = coefficient.trim_start_matches('-');
    let (whole, fraction) = match coefficient.split_once('.') {
        Some((whole, fraction)) => (whole, fraction),
        None => (coefficient, ""),
    };
    let all_digits = format!("{whole}{fraction}");
    let digits = all_digits.trim_start_matches('0');
    if digits.is_empty() {
        return "0".into();
    }
    let end = digits.trim_end_matches('0').len();
    let trimmed = &digits[..end];
    let exp_value = exponent.parse::<i64>().unwrap_or(0);
    let power = exp_value - fraction.len() as i64 + digits.len() as i64 - end as i64;
    format!("{}{}e{}", if negative { "-" } else { "" }, trimmed, power)
}

fn parse_exact_json(text: &str) -> Result<JVal, ()> {
    let mut parser = StrictParser::new(text);
    parser.skip_ws();
    let value = parser.parse_value(0)?;
    parser.skip_ws();
    if parser.offset != parser.bytes.len() {
        return Err(());
    }
    Ok(value)
}

struct JsonSyntaxParser<'a> {
    text: &'a str,
    bytes: &'a [u8],
    offset: usize,
}

impl<'a> JsonSyntaxParser<'a> {
    fn skip_ws(&mut self) {
        while self.offset < self.bytes.len()
            && matches!(self.bytes[self.offset], b' ' | b'\t' | b'\n' | b'\r')
        {
            self.offset += 1;
        }
    }

    fn parse_value(&mut self, depth: usize) -> bool {
        if depth > 512 {
            return false;
        }
        self.skip_ws();
        if self.offset >= self.bytes.len() {
            return false;
        }
        match self.bytes[self.offset] {
            b'"' => self.parse_string(),
            b'{' => self.parse_object(depth),
            b'[' => self.parse_array(depth),
            b't' => self.consume_literal("true"),
            b'f' => self.consume_literal("false"),
            b'n' => self.consume_literal("null"),
            _ => self.parse_number(),
        }
    }

    fn consume_literal(&mut self, literal: &str) -> bool {
        if self.text[self.offset..].starts_with(literal) {
            self.offset += literal.len();
            true
        } else {
            false
        }
    }

    fn parse_string(&mut self) -> bool {
        if self.offset >= self.bytes.len() || self.bytes[self.offset] != b'"' {
            return false;
        }
        self.offset += 1;
        while self.offset < self.bytes.len() {
            let ch = self.bytes[self.offset];
            if ch == b'"' {
                self.offset += 1;
                return true;
            }
            if ch < 0x20 {
                return false;
            }
            if ch == b'\\' {
                self.offset += 1;
                if self.offset >= self.bytes.len() {
                    return false;
                }
                match self.bytes[self.offset] {
                    b'"' | b'\\' | b'/' | b'b' | b'f' | b'n' | b'r' | b't' => self.offset += 1,
                    b'u' => {
                        if self.offset + 4 >= self.bytes.len() {
                            return false;
                        }
                        for i in 1..=4 {
                            let c = self.bytes[self.offset + i];
                            if !(c.is_ascii_hexdigit()) {
                                return false;
                            }
                        }
                        self.offset += 5;
                    }
                    _ => return false,
                }
            } else {
                self.offset += 1;
            }
        }
        false
    }

    fn parse_number(&mut self) -> bool {
        if self.offset < self.bytes.len() && self.bytes[self.offset] == b'-' {
            self.offset += 1;
        }
        if self.offset >= self.bytes.len() {
            return false;
        }
        if self.bytes[self.offset] == b'0' {
            self.offset += 1;
        } else if (b'1'..=b'9').contains(&self.bytes[self.offset]) {
            while self.offset < self.bytes.len() && self.bytes[self.offset].is_ascii_digit() {
                self.offset += 1;
            }
        } else {
            return false;
        }
        if self.offset < self.bytes.len() && self.bytes[self.offset] == b'.' {
            self.offset += 1;
            let start = self.offset;
            while self.offset < self.bytes.len() && self.bytes[self.offset].is_ascii_digit() {
                self.offset += 1;
            }
            if self.offset == start {
                return false;
            }
        }
        if self.offset < self.bytes.len()
            && (self.bytes[self.offset] == b'e' || self.bytes[self.offset] == b'E')
        {
            self.offset += 1;
            if self.offset < self.bytes.len()
                && (self.bytes[self.offset] == b'+' || self.bytes[self.offset] == b'-')
            {
                self.offset += 1;
            }
            let start = self.offset;
            while self.offset < self.bytes.len() && self.bytes[self.offset].is_ascii_digit() {
                self.offset += 1;
            }
            if self.offset == start {
                return false;
            }
        }
        true
    }

    fn parse_array(&mut self, depth: usize) -> bool {
        self.offset += 1;
        self.skip_ws();
        if self.offset < self.bytes.len() && self.bytes[self.offset] == b']' {
            self.offset += 1;
            return true;
        }
        while self.offset < self.bytes.len() {
            if !self.parse_value(depth + 1) {
                return false;
            }
            self.skip_ws();
            if self.offset >= self.bytes.len() {
                return false;
            }
            let ch = self.bytes[self.offset];
            self.offset += 1;
            if ch == b']' {
                return true;
            }
            if ch != b',' {
                return false;
            }
        }
        false
    }

    fn parse_object(&mut self, depth: usize) -> bool {
        self.offset += 1;
        self.skip_ws();
        if self.offset < self.bytes.len() && self.bytes[self.offset] == b'}' {
            self.offset += 1;
            return true;
        }
        while self.offset < self.bytes.len() {
            self.skip_ws();
            if !self.parse_string() {
                return false;
            }
            self.skip_ws();
            if self.offset >= self.bytes.len() || self.bytes[self.offset] != b':' {
                return false;
            }
            self.offset += 1;
            if !self.parse_value(depth + 1) {
                return false;
            }
            self.skip_ws();
            if self.offset >= self.bytes.len() {
                return false;
            }
            let ch = self.bytes[self.offset];
            self.offset += 1;
            if ch == b'}' {
                return true;
            }
            if ch != b',' {
                return false;
            }
        }
        false
    }
}

fn is_valid_json_document(text: &str) -> bool {
    let mut parser = JsonSyntaxParser {
        text,
        bytes: text.as_bytes(),
        offset: 0,
    };
    parser.skip_ws();
    if !parser.parse_value(0) {
        return false;
    }
    parser.skip_ws();
    parser.offset == parser.bytes.len()
}

fn escape_json_string(value: &str) -> String {
    let mut out = String::from("\"");
    for ch in value.chars() {
        match ch {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\u{08}' => out.push_str("\\b"),
            '\u{0c}' => out.push_str("\\f"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

fn js_stringify(value: &JVal) -> String {
    match value {
        JVal::Null => "null".into(),
        JVal::Bool(true) => "true".into(),
        JVal::Bool(false) => "false".into(),
        JVal::Num(n) => js_number_string(*n),
        JVal::Str(s) => escape_json_string(s),
        JVal::Arr(items) => format!(
            "[{}]",
            items.iter().map(js_stringify).collect::<Vec<_>>().join(",")
        ),
        JVal::Obj(entries) => format!(
            "{{{}}}",
            entries
                .iter()
                .map(|(key, value)| format!("{}:{}", escape_json_string(key), js_stringify(value)))
                .collect::<Vec<_>>()
                .join(",")
        ),
    }
}

fn object_get<'a>(object: &'a [(String, JVal)], key: &str) -> Option<&'a JVal> {
    object
        .iter()
        .find(|(name, _)| name == key)
        .map(|(_, value)| value)
}

fn exact_json_equal(actual: &JVal, expected: &JVal) -> bool {
    match (actual, expected) {
        (JVal::Null, JVal::Null) => true,
        (JVal::Bool(a), JVal::Bool(b)) => a == b,
        (JVal::Num(a), JVal::Num(b)) => a == b,
        (JVal::Str(a), JVal::Str(b)) => a == b,
        (JVal::Arr(a), JVal::Arr(b)) => {
            a.len() == b.len() && a.iter().zip(b).all(|(x, y)| exact_json_equal(x, y))
        }
        (JVal::Obj(a), JVal::Obj(b)) => {
            a.len() == b.len()
                && b.iter().all(|(key, value)| {
                    object_get(a, key).is_some_and(|other| exact_json_equal(other, value))
                })
        }
        _ => false,
    }
}

struct RuleEvaluation {
    valid: bool,
    format_passed: Option<bool>,
    answer_valid: Option<bool>,
    checks: Vec<CapabilityScoreCheck>,
}

fn rule_dimension(kind: &str) -> &'static str {
    match kind {
        "json" | "noComma" | "bullets" | "placeholders" => "format",
        _ => "answer",
    }
}

fn evaluate_rule(rule: &CapabilityRule, reply: &str) -> RuleEvaluation {
    let dimension = rule_dimension(&rule.kind).to_string();
    let mut evaluation = RuleEvaluation {
        valid: true,
        format_passed: None,
        answer_valid: None,
        checks: Vec::new(),
    };
    match rule.kind.as_str() {
        "jsonFields" => {
            let parsed = parse_exact_json(js_trim(reply)).ok();
            let object = match &parsed {
                Some(JVal::Obj(entries)) => Some(entries),
                _ => None,
            };
            let format_passed = object.is_some_and(|entries| {
                entries.len() == rule.fields.len()
                    && rule.fields.iter().all(|field| object_get(entries, &field.name).is_some())
            });
            evaluation.valid = format_passed;
            evaluation.format_passed = Some(format_passed);
            evaluation.answer_valid = Some(object.is_some());
            for field in &rule.fields {
                let expected_val = JVal::from_json(&field.value);
                let mut check = CapabilityScoreCheck {
                    kind: rule.kind.clone(),
                    passed: false,
                    dimension: "answer".into(),
                    field: Some(field.name.clone()),
                    count: None,
                    expected: Some(js_stringify(&expected_val)),
                    actual: None,
                };
                if let Some(entries) = object {
                    if let Some(actual) = object_get(entries, &field.name) {
                        check.actual = Some(js_stringify(actual));
                        check.passed = exact_json_equal(actual, &expected_val);
                    }
                }
                evaluation.checks.push(check);
            }
        }
        "json" => {
            let mut body = js_trim(reply);
            if let Some(regex) = CODE_FENCE.as_ref() {
                if let Some(captures) = regex.captures(body) {
                    if let Some(inner) = captures.get(1) {
                        body = js_trim(inner.as_str());
                    }
                }
            }
            let passed = is_valid_json_document(body);
            evaluation.checks.push(CapabilityScoreCheck {
                kind: rule.kind.clone(),
                passed,
                dimension,
                field: None,
                count: None,
                expected: None,
                actual: None,
            });
        }
        "noComma" => {
            let passed = !reply.contains(',');
            evaluation.checks.push(CapabilityScoreCheck {
                kind: rule.kind.clone(),
                passed,
                dimension,
                field: None,
                count: None,
                expected: None,
                actual: None,
            });
        }
        "bullets" => {
            let actual = BULLET_LINE
                .as_ref()
                .map(|regex| regex.find_iter(reply).count())
                .unwrap_or(0) as i64;
            let expected = rule.count;
            evaluation.checks.push(CapabilityScoreCheck {
                kind: rule.kind.clone(),
                passed: actual == expected,
                dimension,
                field: None,
                count: Some(expected),
                expected: Some(expected.to_string()),
                actual: Some(actual.to_string()),
            });
        }
        "placeholders" => {
            let mut opened = false;
            let mut count: i64 = 0;
            for ch in reply.chars() {
                match ch {
                    '\n' | '\r' => opened = false,
                    '[' => opened = true,
                    ']' if opened => {
                        count += 1;
                        opened = false;
                    }
                    _ => {}
                }
            }
            evaluation.checks.push(CapabilityScoreCheck {
                kind: rule.kind.clone(),
                passed: count >= rule.count,
                dimension,
                field: None,
                count: Some(rule.count),
                expected: Some(rule.count.to_string()),
                actual: Some(count.to_string()),
            });
        }
        "choice" => {
            let matches: Vec<regex::Captures<'_>> = CHOICE_ANSWER
                .as_ref()
                .map(|regex| regex.captures_iter(reply).collect())
                .unwrap_or_default();
            let mut valid = matches.len() == 1;
            let mut actual: Option<String> = None;
            if valid {
                if let Some(captures) = matches.first() {
                    let whole = captures.get(0).map(|m| m.end()).unwrap_or(0);
                    if !js_trim(&reply[whole..]).is_empty() {
                        valid = false;
                    } else if let Some(group) = captures.get(1) {
                        actual = Some(group.as_str().to_ascii_uppercase());
                    }
                }
            }
            evaluation.valid = valid;
            evaluation.checks.push(CapabilityScoreCheck {
                kind: rule.kind.clone(),
                passed: valid && actual.as_deref() == Some(rule.answer.as_str()),
                dimension,
                field: None,
                count: None,
                expected: Some(rule.answer.clone()),
                actual,
            });
        }
        "boldInteger" => {
            let mut valid = false;
            let mut actual: Option<String> = None;
            if let Some(captures) = BOLD_INTEGER.as_ref().and_then(|regex| regex.captures(reply)) {
                if let Some(group) = captures.get(1) {
                    if let Ok(parsed) = group.as_str().parse::<i64>() {
                        valid = true;
                        actual = Some(parsed.to_string());
                    }
                }
            }
            evaluation.valid = valid;
            evaluation.checks.push(CapabilityScoreCheck {
                kind: rule.kind.clone(),
                passed: valid && actual.as_deref() == Some(rule.answer.as_str()),
                dimension,
                field: None,
                count: None,
                expected: Some(rule.answer.clone()),
                actual,
            });
        }
        "solution" => {
            let start = reply.find("<solution>");
            let end = reply.find("</solution>");
            let mut valid = match (start, end) {
                (Some(start), Some(end)) => {
                    end > start
                        && start == reply.rfind("<solution>").unwrap_or(usize::MAX)
                        && end == reply.rfind("</solution>").unwrap_or(usize::MAX)
                        && js_trim(&reply[end + "</solution>".len()..]).is_empty()
                }
                _ => false,
            };
            let mut answers: Vec<String> = Vec::new();
            if let (Some(start), Some(end)) = (start, end) {
                if valid {
                    let raw = &reply[start + "<solution>".len()..end];
                    answers = raw.split(',').map(|part| js_trim(part).to_string()).collect();
                    if answers.len() != rule.answers.len() || answers.iter().any(|answer| answer.is_empty()) {
                        valid = false;
                    }
                }
            }
            let normalize = |word: &str| {
                word.to_lowercase()
                    .replace('-', " ")
                    .split_whitespace()
                    .collect::<Vec<_>>()
                    .join(" ")
            };
            evaluation.valid = valid;
            for (index, expected) in rule.answers.iter().enumerate() {
                let mut check = CapabilityScoreCheck {
                    kind: rule.kind.clone(),
                    passed: false,
                    dimension: dimension.clone(),
                    field: None,
                    count: None,
                    expected: Some(expected.clone()),
                    actual: None,
                };
                if valid {
                    if let Some(actual) = answers.get(index) {
                        check.actual = Some(actual.clone());
                        check.passed = normalize(actual) == normalize(expected);
                    }
                }
                evaluation.checks.push(check);
            }
            return evaluation;
        }
        _ => {
            evaluation.valid = false;
            evaluation.checks.push(CapabilityScoreCheck {
                kind: rule.kind.clone(),
                passed: false,
                dimension,
                field: None,
                count: None,
                expected: None,
                actual: None,
            });
        }
    }
    evaluation
}

/// Port of Cockpit Tools' `gradePelicanReply`. Manual cases return `None`.
pub fn grade_capability_reply(entry: &CapabilityCatalogCase, reply: &str) -> Option<CapabilityScore> {
    if entry.rules.is_empty() || is_manual_case(entry) {
        return None;
    }
    let mut base = CapabilityScore {
        version: entry.grader_version.clone(),
        format: None,
        answer: None,
        status: "failed".into(),
        passed: 0,
        total: 0,
        checks: Vec::new(),
    };
    if reply.encode_utf16().count() > GRADING_MAX_CHARS {
        base.status = "tooLong".into();
        return Some(base);
    }
    let evaluations: Vec<RuleEvaluation> = entry
        .rules
        .iter()
        .map(|rule| evaluate_rule(rule, reply))
        .collect();
    let mut checks: Vec<CapabilityScoreCheck> = Vec::new();
    let mut any_invalid = false;
    let mut all_format_passed = true;
    let mut all_answer_valid = true;
    for evaluation in &evaluations {
        if !evaluation.valid {
            any_invalid = true;
        }
        let format_ok = evaluation.format_passed.unwrap_or(evaluation.valid);
        all_format_passed &= format_ok;
        let answer_ok = evaluation.answer_valid.unwrap_or(evaluation.valid);
        all_answer_valid &= answer_ok;
        checks.extend(evaluation.checks.iter().cloned());
    }
    if js_trim(reply).is_empty() {
        for check in &mut checks {
            check.passed = false;
        }
    }
    let passed = checks.iter().filter(|check| check.passed).count() as i64;
    let total = checks.len() as i64;
    let status = if any_invalid {
        "invalid"
    } else if passed == total {
        "passed"
    } else if passed > 0 {
        "partial"
    } else {
        "failed"
    };
    let format_checks_ok = checks
        .iter()
        .filter(|check| check.dimension == "format")
        .all(|check| check.passed);
    let format = if !js_trim(reply).is_empty() && all_format_passed && format_checks_ok {
        Some("passed".to_string())
    } else {
        Some("failed".to_string())
    };
    let answer_checks: Vec<&CapabilityScoreCheck> = checks
        .iter()
        .filter(|check| check.dimension == "answer")
        .collect();
    let answer = if answer_checks.is_empty() {
        None
    } else {
        let answer_passed = answer_checks.iter().filter(|check| check.passed).count();
        let status = if !all_answer_valid {
            "unavailable"
        } else if answer_passed == answer_checks.len() {
            "passed"
        } else if answer_passed > 0 {
            "partial"
        } else {
            "failed"
        };
        Some(status.to_string())
    };
    base.status = status.into();
    base.passed = passed;
    base.total = total;
    base.checks = checks;
    base.format = format;
    base.answer = answer;
    Some(base)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::accounttest::capability_catalog::case_by_id;
    use serde::Deserialize;
    use serde_json::json;

    #[derive(Deserialize)]
    struct Vector {
        case_id: String,
        name: String,
        reply: String,
        expected: serde_json::Value,
    }

    #[test]
    fn matches_cockpit_vectors() {
        let vectors: Vec<Vector> = serde_json::from_str(include_str!(
            "../../tests/capability_grading_vectors.json"
        ))
        .expect("valid vectors");
        assert!(vectors.len() >= 70);
        for vector in vectors {
            let entry = case_by_id(&vector.case_id).expect("known case");
            let got = grade_capability_reply(&entry, &vector.reply).expect("score");
            assert_eq!(
                serde_json::to_value(&got).expect("serialize"),
                vector.expected,
                "{}/{}",
                vector.case_id,
                vector.name
            );
        }
    }

    #[test]
    fn too_long_and_manual_cases() {
        let entry = case_by_id("ifeval1075").expect("case");
        let long = "x".repeat(GRADING_MAX_CHARS + 1);
        let score = grade_capability_reply(&entry, &long).expect("score");
        assert_eq!(score.status, "tooLong");
        assert!(score.format.is_none() && score.answer.is_none());
        assert_eq!(score.total, 0);
        assert!(score.checks.is_empty());

        let candy = case_by_id("candy").expect("case");
        assert!(grade_capability_reply(&candy, "21").is_none());

        // Keep a direct serialization check for empty format/answer nulls.
        let value = serde_json::to_value(&score).expect("json");
        assert_eq!(value["format"], json!(null));
        assert_eq!(value["answer"], json!(null));

        let ascii_limit = "x".repeat(GRADING_MAX_CHARS);
        assert_ne!(grade_capability_reply(&entry, &ascii_limit).expect("score").status, "tooLong");
        let emoji_limit = "😀".repeat(GRADING_MAX_CHARS / 2);
        assert_ne!(grade_capability_reply(&entry, &emoji_limit).expect("score").status, "tooLong");
        let emoji_over = "😀".repeat(GRADING_MAX_CHARS / 2 + 1);
        assert_eq!(grade_capability_reply(&entry, &emoji_over).expect("score").status, "tooLong");
    }
}
