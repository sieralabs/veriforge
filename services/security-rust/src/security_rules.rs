// Deterministic, precision-first security pattern rules for POST /v1/scan.
//
// These rules complement the path-traversal check in main.rs. They are
// syntactic pattern checks over masked source (comments removed, string
// contents blanked in the code view and preserved in the raw view), not a
// dataflow or taint analysis and not a SAST replacement: each rule fires
// only on a high-signal sink/configuration shape, safe forms (parameterized
// queries, argument-array process execution, sanitized HTML, safe loaders,
// explicit allowlists, and similar traps) are deliberately not reported,
// and an empty result is not proof that source is safe.
//
// Categories follow the Security Patterns Bank taxonomy: injection, auth,
// access-control, xss, deserialization, ssrf, crypto misuse, and dos.

use crate::ScanFinding;

pub struct RuleSpec {
    pub id: &'static str,
    // Category and summary document the catalog scope for readers and
    // tests; the scan path itself only needs id and severity.
    #[allow(dead_code)]
    pub category: &'static str,
    pub severity: &'static str,
    #[allow(dead_code)]
    pub summary: &'static str,
}

/// The 20 pattern rules added on top of the existing path-traversal check,
/// for 21 deterministic scan rules in total.
pub const RULES: &[RuleSpec] = &[
    RuleSpec {
        id: "sql-injection",
        category: "injection",
        severity: "high",
        summary:
            "SQL text built by interpolation, concatenation, or formatting reaches a query sink",
    },
    RuleSpec {
        id: "command-injection",
        category: "injection",
        severity: "high",
        summary: "Dynamic input reaches a shell execution sink",
    },
    RuleSpec {
        id: "code-injection",
        category: "injection",
        severity: "high",
        summary: "Dynamic input reaches eval/exec or an equivalent code-evaluation sink",
    },
    RuleSpec {
        id: "hardcoded-secret",
        category: "auth",
        severity: "high",
        summary: "A secret-named variable is assigned a long literal credential",
    },
    RuleSpec {
        id: "tls-verification-disabled",
        category: "auth",
        severity: "high",
        summary: "TLS certificate verification is explicitly disabled",
    },
    RuleSpec {
        id: "jwt-verification-disabled",
        category: "auth",
        severity: "high",
        summary: "JWT signature verification is explicitly disabled",
    },
    RuleSpec {
        id: "permissive-cors-credentials",
        category: "access-control",
        severity: "high",
        summary: "Wildcard CORS origin is combined with credentialed requests",
    },
    RuleSpec {
        id: "allow-any-authorization",
        category: "access-control",
        severity: "medium",
        summary: "An endpoint explicitly allows unauthenticated access",
    },
    RuleSpec {
        id: "open-redirect",
        category: "access-control",
        severity: "medium",
        summary: "A redirect target comes directly from request input",
    },
    RuleSpec {
        id: "xss-raw-html-sink",
        category: "xss",
        severity: "high",
        summary: "Dynamic HTML reaches a raw HTML sink without a sanitizer",
    },
    RuleSpec {
        id: "xss-autoescape-disabled",
        category: "xss",
        severity: "high",
        summary: "Template autoescaping is disabled or dynamic content is marked safe",
    },
    RuleSpec {
        id: "unsafe-deserialization",
        category: "deserialization",
        severity: "high",
        summary: "An unsafe deserializer (pickle, unsafe YAML, marshal, and similar) is used",
    },
    RuleSpec {
        id: "xxe-entity-resolution",
        category: "deserialization",
        severity: "high",
        summary: "XML external entity resolution is explicitly enabled",
    },
    RuleSpec {
        id: "ssrf-request-url",
        category: "ssrf",
        severity: "high",
        summary: "A server-side HTTP request URL comes directly from request input",
    },
    RuleSpec {
        id: "weak-hash-security-context",
        category: "crypto",
        severity: "medium",
        summary: "MD5 or SHA-1 is applied in a password, token, or credential context",
    },
    RuleSpec {
        id: "weak-random-security-context",
        category: "crypto",
        severity: "high",
        summary: "A non-cryptographic PRNG generates a token, session, OTP, or similar value",
    },
    RuleSpec {
        id: "insecure-cipher",
        category: "crypto",
        severity: "high",
        summary: "ECB mode, DES, RC4, or the deprecated Node createCipher API is used",
    },
    RuleSpec {
        id: "catastrophic-regex",
        category: "dos",
        severity: "medium",
        summary:
            "A regular expression contains a nested quantifier prone to catastrophic backtracking",
    },
    RuleSpec {
        id: "unbounded-request-body",
        category: "dos",
        severity: "medium",
        summary: "A request body is read fully with no size limit in the source",
    },
    RuleSpec {
        id: "unsafe-archive-extraction",
        category: "dos",
        severity: "high",
        summary: "An archive is extracted without a data filter or validated member list",
    },
];

const MAX_RULE_FINDINGS: usize = 200;

const REQUEST_SOURCE_MARKERS: &[&str] = &[
    "request.args",
    "request.values",
    "request.form",
    "request.query",
    "request.params",
    "request.get",
    "request.post",
    "request.headers",
    "request.json",
    "req.query",
    "req.params",
    "req.body",
    "req.headers",
    "params.get",
    "query_params",
    "searchparams.get",
    "r.url.query",
    "ctx.query",
    "c.query",
    "input.get",
    "request.url",
    "req.url",
    "request.host",
    "req.hostname",
];

const SECURITY_CONTEXT_MARKERS: &[&str] = &[
    "password",
    "passwd",
    "token",
    "secret",
    "auth",
    "session",
    "credential",
    "signature",
    "otp",
    "nonce",
    "api_key",
    "apikey",
    "csrf",
    "reset",
];

struct Statement {
    code: String,
    raw: String,
    lower_code: String,
    lower_raw: String,
    compact_code: String,
    compact_raw: String,
}

struct FileContext {
    python: bool,
    javascript: bool,
    has_body_limit: bool,
    has_object_input_filter: bool,
}

fn severity_for(rule_id: &str) -> &'static str {
    RULES
        .iter()
        .find(|rule| rule.id == rule_id)
        .map(|rule| rule.severity)
        .unwrap_or("medium")
}

fn finding(rule_id: &str, line: usize, detail: &str) -> ScanFinding {
    ScanFinding {
        severity: severity_for(rule_id),
        line,
        message: format!("{rule_id}: {detail} at line {line}"),
    }
}

fn compact(text: &str) -> String {
    text.chars().filter(|c| !c.is_ascii_whitespace()).collect()
}

fn contains_any(haystack: &str, needles: &[&str]) -> bool {
    needles.iter().any(|needle| haystack.contains(needle))
}

/// Matches of `needle` in `lower_code` as (start, end) byte ranges, where
/// the preceding byte cannot be part of a longer identifier (so
/// `literal_eval(` does not match `eval(`). Whitespace is tolerated around
/// `.` and before `(` in the needle, so `os . system (cmd)` still matches
/// `os.system(`; the returned end is just past the matched needle text.
fn call_matches(lower_code: &str, needle: &str) -> Vec<(usize, usize)> {
    let haystack = lower_code.as_bytes();
    let pattern = needle.as_bytes();
    let mut matches = Vec::new();
    if pattern.is_empty() || haystack.len() < pattern.len() {
        return matches;
    }
    for start in 0..haystack.len() {
        if haystack[start] != pattern[0] {
            continue;
        }
        let before_ok = start == 0
            || !(haystack[start - 1].is_ascii_alphanumeric() || haystack[start - 1] == b'_');
        if !before_ok {
            continue;
        }
        let mut hay = start;
        let mut pat = 0;
        let mut matched = true;
        while pat < pattern.len() {
            let expected = pattern[pat];
            if expected == b' ' {
                if hay >= haystack.len() || !haystack[hay].is_ascii_whitespace() {
                    matched = false;
                    break;
                }
                while hay < haystack.len() && haystack[hay].is_ascii_whitespace() {
                    hay += 1;
                }
                pat += 1;
                continue;
            }
            if expected == b'.' || expected == b'(' {
                while hay < haystack.len() && haystack[hay].is_ascii_whitespace() {
                    hay += 1;
                }
            }
            if hay >= haystack.len() || haystack[hay] != expected {
                matched = false;
                break;
            }
            hay += 1;
            pat += 1;
            if expected == b'.' {
                while hay < haystack.len() && haystack[hay].is_ascii_whitespace() {
                    hay += 1;
                }
            }
        }
        if matched {
            matches.push((start, hay));
        }
    }
    matches
}

fn call_positions(lower_code: &str, needle: &str) -> Vec<usize> {
    call_matches(lower_code, needle)
        .into_iter()
        .map(|(start, _end)| start)
        .collect()
}

fn has_call(lower_code: &str, needle: &str) -> bool {
    !call_positions(lower_code, needle).is_empty()
}

/// The argument text of the first call matching `needle`, as aligned
/// (code, raw) slices. The code view has string contents blanked, so its
/// parentheses are reliable for finding the matching close paren.
fn call_segment<'a>(statement: &'a Statement, needle: &str) -> Option<(&'a str, &'a str)> {
    let position = call_positions(&statement.lower_code, needle)
        .into_iter()
        .next()?;
    call_segment_at(statement, needle, position)
}

fn call_segment_at<'a>(
    statement: &'a Statement,
    needle: &str,
    position: usize,
) -> Option<(&'a str, &'a str)> {
    let end = call_matches(&statement.lower_code, needle)
        .into_iter()
        .find(|(start, _end)| *start == position)
        .map(|(_start, end)| end)?;
    let open = end - 1;
    if statement.code.as_bytes().get(open) != Some(&b'(') {
        return None;
    }
    let bytes = statement.code.as_bytes();
    let mut depth = 0i64;
    let mut end = statement.code.len();
    for (offset, &byte) in bytes.iter().enumerate().skip(open) {
        match byte {
            b'(' | b'[' | b'{' => depth += 1,
            b')' | b']' | b'}' => {
                depth -= 1;
                if depth == 0 {
                    end = offset;
                    break;
                }
            }
            _ => {}
        }
    }
    Some((
        &statement.code[open + 1..end],
        &statement.raw[open + 1..end],
    ))
}

/// First top-level argument of a call segment, split on commas that are not
/// nested inside brackets in the code view.
fn first_argument<'a>(code: &'a str, raw: &'a str) -> (&'a str, &'a str) {
    let bytes = code.as_bytes();
    let mut depth = 0i64;
    for (offset, &byte) in bytes.iter().enumerate() {
        match byte {
            b'(' | b'[' | b'{' => depth += 1,
            b')' | b']' | b'}' => depth -= 1,
            b',' if depth == 0 => return (&code[..offset], &raw[..offset]),
            _ => {}
        }
    }
    (code, raw)
}

/// Split aligned (code, raw) text on a delimiter that is not nested inside
/// brackets in the code view.
fn split_top_level<'a>(code: &'a str, raw: &'a str, delimiter: u8) -> Vec<(&'a str, &'a str)> {
    let bytes = code.as_bytes();
    let mut segments = Vec::new();
    let mut depth = 0i64;
    let mut start = 0;
    for (offset, &byte) in bytes.iter().enumerate() {
        match byte {
            b'(' | b'[' | b'{' => depth += 1,
            b')' | b']' | b'}' => depth -= 1,
            byte if byte == delimiter && depth == 0 => {
                segments.push((&code[start..offset], &raw[start..offset]));
                start = offset + 1;
            }
            _ => {}
        }
    }
    segments.push((&code[start..], &raw[start..]));
    segments
}

fn has_identifier(code: &str) -> bool {
    code.chars().any(|c| c.is_alphabetic() || c == '_')
}

/// Whether an expression is built from a runtime value rather than being a
/// plain literal. Parameterized forms such as `execute("...?", (value,))`
/// keep the dynamic value outside the first argument and stay unreported.
fn is_dynamic(code: &str, raw: &str) -> bool {
    let raw_trimmed = raw.trim_start();
    let lower_raw = raw_trimmed.to_ascii_lowercase();
    if raw_trimmed.contains("${") {
        return true;
    }
    // Python f-string with a replacement field.
    if (lower_raw.starts_with("f\"") || lower_raw.starts_with("f'"))
        && raw_trimmed.contains('{')
        && has_identifier(code)
    {
        return true;
    }
    let lower_code = code.to_ascii_lowercase();
    if lower_code.contains(".format(") || lower_code.contains("sprintf(") {
        return true;
    }
    // Strip a Python-style literal prefix (r, b, u, rb, ...) so prefixed
    // literals are treated as literals; f-strings were handled above.
    let literal_text = {
        let prefix_len = raw_trimmed
            .chars()
            .take_while(|c| matches!(c, 'r' | 'R' | 'b' | 'B' | 'u' | 'U'))
            .map(char::len_utf8)
            .sum::<usize>();
        if prefix_len > 0 && prefix_len <= 2 && raw_trimmed[prefix_len..].starts_with(['"', '\'']) {
            &raw_trimmed[prefix_len..]
        } else {
            raw_trimmed
        }
    };
    if let Some(quote) = literal_text
        .chars()
        .next()
        .filter(|c| matches!(c, '"' | '\'' | '`'))
    {
        let raw_trimmed = literal_text;
        // Literal-led expression: dynamic only when concatenated or
        // %-formatted with a runtime value after the closing quote.
        let mut escaped = false;
        for (offset, character) in raw_trimmed.char_indices().skip(1) {
            if escaped {
                escaped = false;
                continue;
            }
            match character {
                '\\' => escaped = true,
                c if c == quote => {
                    let rest_raw = &raw_trimmed[offset + c.len_utf8()..];
                    let rest_code = &code[code.len() - rest_raw.len().min(code.len())..];
                    return (rest_raw.contains('+') || rest_raw.contains('%'))
                        && has_identifier(rest_code);
                }
                _ => {}
            }
        }
        return false;
    }
    let code_trimmed = code.trim_start();
    let first_word: String = code_trimmed
        .chars()
        .take_while(|c| c.is_ascii_alphanumeric() || *c == '_')
        .collect::<String>()
        .to_ascii_lowercase();
    if matches!(
        first_word.as_str(),
        "true" | "false" | "null" | "none" | "undefined" | "nil"
    ) {
        return false;
    }
    if code_trimmed
        .chars()
        .next()
        .is_some_and(|c| c.is_ascii_digit())
    {
        return false;
    }
    has_identifier(code)
}

fn identifiers(lower_code: &str) -> Vec<&str> {
    lower_code
        .split(|c: char| !(c.is_alphanumeric() || c == '_'))
        .filter(|token| !token.is_empty())
        .collect()
}

fn has_security_context(statement: &Statement) -> bool {
    identifiers(&statement.lower_code).iter().any(|token| {
        !token.contains("tokenizer")
            && !token.contains("tokenize")
            && SECURITY_CONTEXT_MARKERS
                .iter()
                .any(|marker| token.contains(marker))
    })
}

fn check_sql_injection(statement: &Statement) -> bool {
    let raw = &statement.lower_raw;
    let sql_shape = (raw.contains("select ") && raw.contains(" from "))
        || raw.contains("insert into ")
        || (raw.contains("update ") && raw.contains(" set "))
        || raw.contains("delete from ")
        || raw.contains("drop table ")
        || raw.contains("union select");
    if !sql_shape {
        return false;
    }
    // Dynamic construction inside the first argument of a query sink.
    // Parameterized calls keep the runtime value in a later argument, so
    // execute("... WHERE id = ?", (user_id,)) is not reported.
    for needle in [
        "execute(",
        "executemany(",
        "executequery(",
        "query(",
        "queryrow(",
        "exec(",
        "execcontext(",
        "prepare(",
        "raw(",
    ] {
        if let Some((code, raw_arg)) = call_segment(statement, needle) {
            let (code, raw_arg) = first_argument(code, raw_arg);
            if is_dynamic(code, raw_arg) {
                return true;
            }
        }
    }
    // Assignment to a query-named variable built from a runtime value.
    let query_target = identifiers(&statement.lower_code)
        .iter()
        .any(|token| matches!(*token, "query" | "sql" | "statement" | "sqltext"));
    if query_target {
        if let Some(equal) = statement.code.find('=') {
            if !statement.code[equal..].starts_with("==")
                && is_dynamic(&statement.code[equal + 1..], &statement.raw[equal + 1..])
            {
                return true;
            }
        }
    }
    false
}

fn check_command_injection(statement: &Statement, context: &FileContext) -> bool {
    for needle in [
        "os.system(",
        "os.popen(",
        "execsync(",
        "child_process.exec(",
    ] {
        if let Some((code, raw)) = call_segment(statement, needle) {
            let (code, raw) = first_argument(code, raw);
            if is_dynamic(code, raw) {
                return true;
            }
        }
    }
    // subprocess / spawn with an explicit shell and a dynamic command.
    if (statement.lower_code.contains("subprocess.")
        || has_call(&statement.lower_code, "spawn(")
        || has_call(&statement.lower_code, "spawnsync(")
        || has_call(&statement.lower_code, "execfile("))
        && (statement.compact_code.contains("shell=true")
            || statement.compact_code.contains("shell:true"))
    {
        for needle in [
            "subprocess.run(",
            "subprocess.call(",
            "subprocess.popen(",
            "subprocess.check_output(",
            "subprocess.check_call(",
            "spawn(",
            "spawnsync(",
            "execfile(",
        ] {
            if let Some((code, raw)) = call_segment(statement, needle) {
                let arguments = split_top_level(code, raw, b',');
                // The command itself (first argument) and, for spawn-style
                // APIs, the argument array (second argument). Option values
                // such as cwd=workdir are not shell input.
                let checked = if matches!(needle, "spawn(" | "spawnsync(" | "execfile(") {
                    2
                } else {
                    1
                };
                if arguments
                    .iter()
                    .take(checked)
                    .any(|(code, raw)| is_dynamic(code, raw))
                {
                    return true;
                }
            }
        }
    }
    // Java: Runtime.exec with a built string, or ProcessBuilder via sh -c.
    if statement.lower_code.contains("runtime") && statement.lower_code.contains(".exec(") {
        if let Some((code, raw)) = call_segment(statement, "exec(") {
            let (code, raw) = first_argument(code, raw);
            if is_dynamic(code, raw) {
                return true;
            }
        }
    }
    if statement.lower_code.contains("processbuilder")
        && (statement.lower_raw.contains("\"sh\"")
            || statement.lower_raw.contains("\"bash\"")
            || statement.lower_raw.contains("\"-c\""))
        && call_segment(statement, "processbuilder(").is_some_and(|(code, _raw)| {
            // String literals are blanked in the code view, so any remaining
            // identifier is a runtime argument to the shell command.
            has_identifier(code)
        })
    {
        return true;
    }
    // Bare exec() in JavaScript is child_process.exec by convention; in
    // Python it is code evaluation and handled by the code-injection rule.
    if context.javascript && !context.python {
        for position in call_positions(&statement.lower_code, "exec(") {
            let before = statement.code[..position].trim_end();
            if before.ends_with('.') {
                continue;
            }
            if let Some((code, raw)) = call_segment_at(statement, "exec(", position) {
                let (code, raw) = first_argument(code, raw);
                if is_dynamic(code, raw) {
                    return true;
                }
            }
        }
    }
    false
}

fn check_code_injection(statement: &Statement, context: &FileContext) -> bool {
    if let Some((code, raw)) = call_segment(statement, "eval(") {
        let (code, raw) = first_argument(code, raw);
        if is_dynamic(code, raw) {
            return true;
        }
    }
    if context.python {
        if let Some((code, raw)) = call_segment(statement, "exec(") {
            let before_ok = call_positions(&statement.lower_code, "exec(")
                .first()
                .is_some_and(|position| !statement.code[..*position].trim_end().ends_with('.'));
            if before_ok {
                let (code, raw) = first_argument(code, raw);
                if is_dynamic(code, raw) {
                    return true;
                }
            }
        }
        if let Some((code, raw)) = call_segment(statement, "compile(") {
            if statement.lower_raw.contains("\"exec\"")
                || statement.lower_raw.contains("'exec'")
                || statement.lower_raw.contains("\"eval\"")
                || statement.lower_raw.contains("'eval'")
            {
                let (code, raw) = first_argument(code, raw);
                if is_dynamic(code, raw) {
                    return true;
                }
            }
        }
    }
    for needle in [
        "new function(",
        "vm.runinnewcontext(",
        "vm.runinthiscontext(",
        "vm.runincontext(",
        "render_template_string(",
        "from_string(",
    ] {
        if let Some((code, raw)) = call_segment(statement, needle) {
            let (code, raw) = first_argument(code, raw);
            if is_dynamic(code, raw) {
                return true;
            }
        }
    }
    false
}

fn check_hardcoded_secret(statement: &Statement) -> bool {
    // Known credential shapes anywhere in a literal. The value itself is
    // never copied into the finding message.
    for prefix in ["ghp_", "github_pat_", "sk_live_", "xoxb-", "xoxp-"] {
        if let Some(position) = statement.raw.find(prefix) {
            let tail = &statement.raw[position + prefix.len()..];
            let length = tail
                .chars()
                .take_while(|c| c.is_ascii_alphanumeric() || *c == '_' || *c == '-')
                .count();
            let lowered_tail = tail.to_ascii_lowercase();
            if length >= 16
                && !lowered_tail.starts_with("example")
                && !lowered_tail.starts_with("placeholder")
            {
                return true;
            }
        }
    }
    if statement.raw.contains("-----BEGIN") && statement.raw.contains("PRIVATE KEY-----") {
        return true;
    }
    const SECRET_NAME_MARKERS: &[&str] = &[
        "password",
        "passwd",
        "secret",
        "api_key",
        "apikey",
        "access_token",
        "accesstoken",
        "auth_token",
        "authtoken",
        "client_secret",
        "clientsecret",
        "private_key",
        "privatekey",
        "encryption_key",
        "encryptionkey",
    ];
    const NAME_SUFFIX_EXCLUSIONS: &[&str] = &[
        "_hash",
        "_name",
        "_env",
        "_field",
        "_type",
        "_id",
        "_url",
        "_path",
        "_file",
        "_length",
        "_count",
        "_header",
        "_label",
        "_hint",
        "_policy",
        "_required",
    ];
    let code_bytes = statement.lower_code.as_bytes();
    let mut index = 0;
    while index < code_bytes.len() {
        if !(code_bytes[index].is_ascii_alphabetic() || code_bytes[index] == b'_') {
            index += 1;
            continue;
        }
        let start = index;
        while index < code_bytes.len()
            && (code_bytes[index].is_ascii_alphanumeric() || code_bytes[index] == b'_')
        {
            index += 1;
        }
        let name = &statement.lower_code[start..index];
        if !SECRET_NAME_MARKERS
            .iter()
            .any(|marker| name.contains(marker))
            || NAME_SUFFIX_EXCLUSIONS
                .iter()
                .any(|suffix| name.ends_with(suffix))
        {
            continue;
        }
        let after_name = &statement.code[index..];
        let rest_code = after_name.trim_start();
        let rest_offset = statement.code.len() - rest_code.len();
        // Separator forms: `name = value`, `name := value`,
        // `name: type = value`, `name type = value`, and the object/dict
        // form `name: value`. Comparisons (==, ===) are not assignments.
        let value_offset = if let Some(stripped) = rest_code.strip_prefix(":=") {
            let _ = stripped;
            rest_offset + 2
        } else if rest_code.starts_with('=') && !rest_code.starts_with("==") {
            rest_offset + 1
        } else if rest_code.starts_with(':') && !rest_code.starts_with("::") {
            let after_colon_raw = statement.raw[rest_offset + 1..].trim_start();
            if after_colon_raw.starts_with('"') || after_colon_raw.starts_with('\'') {
                rest_offset + 1
            } else if let Some(equal) = rest_code.find('=') {
                let type_part = &rest_code[1..equal];
                if type_part.len() <= 40
                    && type_part.chars().all(|c| {
                        c.is_alphanumeric() || matches!(c, '_' | '.' | '[' | ']' | '|' | ' ')
                    })
                    && !rest_code[equal..].starts_with("==")
                {
                    rest_offset + equal + 1
                } else {
                    continue;
                }
            } else {
                continue;
            }
        } else if let Some(equal) = rest_code.find('=') {
            // Typed declaration without a colon, e.g. Go `var apiKey string = ...`.
            let type_part = &rest_code[..equal];
            if !type_part.trim().is_empty()
                && type_part.len() <= 40
                && type_part
                    .chars()
                    .all(|c| c.is_alphanumeric() || matches!(c, '_' | '.' | '[' | ']' | '*' | ' '))
                && !rest_code[equal..].starts_with("==")
            {
                rest_offset + equal + 1
            } else {
                continue;
            }
        } else {
            continue;
        };
        let value_raw = statement.raw[value_offset..].trim_start();
        let Some(quote) = value_raw.chars().next().filter(|c| matches!(c, '"' | '\'')) else {
            // Environment lookup with a long literal fallback credential.
            let lower_value = value_raw.to_ascii_lowercase();
            if contains_any(
                &lower_value,
                &["getenv", "environ", "process.env", "env::var"],
            ) && literal_contents(value_raw).iter().any(|literal| {
                literal.len() >= 12
                    && literal.split_whitespace().count() <= 2
                    && !literal
                        .chars()
                        .all(|c| c.is_ascii_uppercase() || c == '_' || c.is_ascii_digit())
                    && !contains_any(
                        &literal.to_ascii_lowercase(),
                        &["example", "changeme", "placeholder", "dummy", "sample"],
                    )
            }) {
                return true;
            }
            continue;
        };
        let mut literal = String::new();
        let mut escaped = false;
        for character in value_raw.chars().skip(1) {
            if escaped {
                literal.push(character);
                escaped = false;
            } else if character == '\\' {
                escaped = true;
            } else if character == quote {
                break;
            } else {
                literal.push(character);
            }
        }
        if literal.len() < 12 {
            continue;
        }
        if literal.split_whitespace().count() > 2 {
            continue;
        }
        let lowered = literal.to_ascii_lowercase();
        if contains_any(
            &lowered,
            &[
                "example",
                "changeme",
                "change-me",
                "placeholder",
                "your-",
                "your_",
                "xxx",
                "dummy",
                "sample",
                "redacted",
                "test-",
                "test_",
                "fake",
                "${",
                "<",
                "http://",
                "https://",
            ],
        ) {
            continue;
        }
        if literal.chars().all(|c| literal.starts_with(c)) {
            continue;
        }
        return true;
    }
    false
}

fn check_tls_verification_disabled(statement: &Statement) -> bool {
    let compact_raw = &statement.compact_raw;
    if contains_any(
        compact_raw,
        &[
            "insecureskipverify:true",
            "insecureskipverify=true",
            "rejectunauthorized:false",
            "cert_none",
            "check_hostname=false",
            "ssl_verify=false",
            "tls_verify=false",
            "verify_mode=ssl.cert_none",
            "create_unverified_context",
        ],
    ) {
        return true;
    }
    if compact_raw.contains("node_tls_reject_unauthorized")
        && (compact_raw.contains("=0")
            || compact_raw.contains(":\"0\"")
            || compact_raw.contains(":'0'")
            || compact_raw.contains("=\"0\""))
    {
        return true;
    }
    if statement.lower_raw.contains("--no-check-certificate") {
        return true;
    }
    if statement.lower_raw.contains("curl") {
        // Short-flag clusters such as -k, -ks, or a trailing -k; -K (config
        // file) is a different flag and stays unreported.
        let insecure_flag = statement
            .raw
            .split(|c: char| !(c.is_ascii_alphanumeric() || c == '-'))
            .any(|token| {
                token == "--insecure"
                    || (token.starts_with('-')
                        && !token.starts_with("--")
                        && token[1..].chars().all(|c| c.is_ascii_alphabetic())
                        && token[1..].contains('k'))
            });
        if insecure_flag {
            return true;
        }
    }
    // Bare verify=False only with a TLS/HTTP client context, so JWT and
    // signature-verification parameters are not double-reported here.
    compact_raw.contains("verify=false")
        && !statement.lower_code.contains("jwt")
        && contains_any(
            &statement.lower_code,
            &[
                "requests",
                "httpx",
                "urllib",
                "ssl",
                "tls",
                "https",
                "session",
                "client",
                "verify_mode",
                "cert",
            ],
        )
}

fn check_jwt_verification_disabled(statement: &Statement) -> bool {
    if !statement.lower_code.contains("jwt") {
        return false;
    }
    if statement.lower_code.contains("algorithms")
        && (statement.compact_raw.contains("\"none\"") || statement.compact_raw.contains("'none'"))
    {
        return true;
    }
    contains_any(
        &statement.compact_raw,
        &[
            "verify=false",
            "verify_signature=false",
            "\"verify_signature\":false",
            "'verify_signature':false",
            "verifysignature=false",
            "signature_verification=false",
            "verify_signature:false",
        ],
    )
}

fn check_allow_any_authorization(statement: &Statement) -> bool {
    if statement.lower_code.contains("permission_classes") && statement.code.contains("AllowAny") {
        return true;
    }
    if statement.code.contains("@PermitAll") {
        return true;
    }
    if statement.lower_code.contains(".permitall(")
        && (statement.lower_raw.contains("\"/**\"")
            || statement.lower_raw.contains("'/**'")
            || statement.lower_code.contains("anyrequest()"))
    {
        return true;
    }
    false
}

fn first_argument_has_request_source(statement: &Statement, needles: &[&str]) -> bool {
    for needle in needles {
        if let Some((code, raw)) = call_segment(statement, needle) {
            let (code, _raw) = first_argument(code, raw);
            let lower = code.to_ascii_lowercase();
            if REQUEST_SOURCE_MARKERS
                .iter()
                .any(|marker| lower.contains(marker))
            {
                return true;
            }
        }
    }
    false
}

fn check_open_redirect(statement: &Statement) -> bool {
    first_argument_has_request_source(
        statement,
        &[
            "redirect(",
            "redirectresponse(",
            "sendredirect(",
            "httpresponseredirect(",
        ],
    )
}

fn check_ssrf_request_url(statement: &Statement) -> bool {
    first_argument_has_request_source(
        statement,
        &[
            "requests.get(",
            "requests.post(",
            "requests.put(",
            "requests.delete(",
            "requests.head(",
            "requests.request(",
            "httpx.get(",
            "httpx.post(",
            "httpx.put(",
            "httpx.delete(",
            "httpx.head(",
            "httpx.request(",
            "urllib.request.urlopen(",
            "urlopen(",
            "fetch(",
            "axios.get(",
            "axios.post(",
            "axios.put(",
            "axios.delete(",
            "axios.head(",
            "axios.request(",
            "http.get(",
            "http.post(",
            "http.head(",
            "reqwest::get(",
            "ureq::get(",
            "net::http.get(",
            "faraday.get(",
        ],
    )
}

fn segment_has_sanitizer(code: &str) -> bool {
    let lower = code.to_ascii_lowercase();
    if lower.contains("bleach.clean") || has_call(&lower, "xss(") {
        return true;
    }
    identifiers(&lower).iter().any(|token| {
        *token == "dompurify"
            || token.starts_with("sanitize")
            || token.starts_with("escapehtml")
            || *token == "escape_html"
    })
}

/// Dynamic content with at least one top-level concatenated segment that is
/// not passed through a sanitizer, so `sanitize(a) + userHtml` is reported
/// while `sanitize(userHtml)` is not.
fn is_unsanitized_dynamic(code: &str, raw: &str) -> bool {
    let interpolations = raw.matches("${").count();
    if interpolations > 0 {
        let sanitizer_calls = identifiers(&code.to_ascii_lowercase())
            .iter()
            .filter(|token| {
                **token == "dompurify"
                    || token.starts_with("sanitize")
                    || token.starts_with("escapehtml")
            })
            .count();
        if interpolations > sanitizer_calls {
            return true;
        }
    }
    split_top_level(code, raw, b'+')
        .iter()
        .any(|(segment_code, segment_raw)| {
            is_dynamic(segment_code, segment_raw) && !segment_has_sanitizer(segment_code)
        })
}

fn check_xss_raw_html_sink(statement: &Statement) -> bool {
    for marker in [".innerhtml", ".outerhtml"] {
        if let Some(position) = statement.lower_code.find(marker) {
            let rest_code = &statement.code[position + marker.len()..];
            let rest_raw = &statement.raw[position + marker.len()..];
            if let Some(equal) = rest_code.find('=') {
                if !rest_code[equal..].starts_with("==")
                    && is_unsanitized_dynamic(&rest_code[equal + 1..], &rest_raw[equal + 1..])
                {
                    return true;
                }
            }
        }
    }
    if let Some((code, raw)) = call_segment(statement, "document.write(")
        .or_else(|| call_segment(statement, "document.writeln("))
    {
        if split_top_level(code, raw, b',')
            .iter()
            .any(|(code, raw)| is_unsanitized_dynamic(code, raw))
        {
            return true;
        }
    }
    if let Some((code, raw)) = call_segment(statement, "insertadjacenthtml(") {
        // Second top-level argument is the HTML payload.
        let arguments = split_top_level(code, raw, b',');
        if let Some((code, raw)) = arguments.get(1) {
            if is_unsanitized_dynamic(code, raw) {
                return true;
            }
        }
    }
    if statement.lower_code.contains("dangerouslysetinnerhtml") {
        if let Some(position) = statement.lower_code.find("__html") {
            let rest_code = &statement.code[position + "__html".len()..];
            let rest_raw = &statement.raw[position + "__html".len()..];
            if let Some(colon) = rest_code.find(':') {
                if is_unsanitized_dynamic(&rest_code[colon + 1..], &rest_raw[colon + 1..]) {
                    return true;
                }
            }
        }
    }
    if let Some((code, raw)) = call_segment(statement, "bypasssecuritytrusthtml(") {
        let (code, raw) = first_argument(code, raw);
        if is_unsanitized_dynamic(code, raw) {
            return true;
        }
    }
    if let Some(position) = statement.lower_raw.find("v-html") {
        let rest = &statement.raw[position + "v-html".len()..];
        if let Some(equal) = rest.find('=') {
            let value = rest[equal + 1..].trim_start();
            if let Some(quote) = value.chars().next().filter(|c| matches!(c, '"' | '\'')) {
                let inner = value[quote.len_utf8()..]
                    .split(quote)
                    .next()
                    .unwrap_or_default()
                    .trim_start();
                if has_identifier(inner)
                    && !segment_has_sanitizer(inner)
                    && !inner.starts_with('<')
                    && !inner.starts_with('\'')
                    && !inner.starts_with('"')
                {
                    return true;
                }
            }
        }
    }
    false
}

fn check_xss_autoescape_disabled(statement: &Statement) -> bool {
    if contains_any(
        &statement.compact_raw,
        &[
            "autoescape=false",
            "autoescape:false",
            "{%autoescapeoff%}",
            "autoescapeoff",
        ],
    ) && statement.lower_raw.contains("autoescape")
    {
        return true;
    }
    for needle in ["mark_safe(", "markup(", "template.html("] {
        if let Some((code, raw)) = call_segment(statement, needle) {
            let (code, raw) = first_argument(code, raw);
            if is_unsanitized_dynamic(code, raw) {
                return true;
            }
        }
    }
    // Jinja/Django |safe filter applied to a template variable.
    statement.raw.contains("{{")
        && statement.compact_raw.contains("|safe")
        && !statement.raw.contains("{{ \"")
        && !statement.raw.contains("{{\"")
        && !statement.raw.contains("{{ '")
}

fn check_unsafe_deserialization(statement: &Statement, context: &FileContext) -> bool {
    for needle in [
        "pickle.load(",
        "pickle.loads(",
        "dill.load(",
        "dill.loads(",
        "marshal.load(",
        "marshal.loads(",
        "yaml.unsafe_load(",
        "unserialize(",
        "readobject(",
        "xmldecoder(",
    ] {
        if has_call(&statement.lower_code, needle) {
            if needle == "readobject(" && context.has_object_input_filter {
                continue;
            }
            return true;
        }
    }
    if statement.lower_code.contains("objectinputstream") && !context.has_object_input_filter {
        return true;
    }
    if statement.lower_code.contains("binaryformatter")
        && statement.lower_code.contains("deserialize")
    {
        return true;
    }
    if has_call(&statement.lower_code, "yaml.load(")
        && !identifiers(&statement.lower_code)
            .iter()
            .any(|token| matches!(*token, "safeloader" | "safe_loader"))
    {
        return true;
    }
    if has_call(&statement.lower_code, "torch.load(")
        && !statement.compact_code.contains("weights_only=true")
    {
        return true;
    }
    false
}

fn check_xxe_entity_resolution(statement: &Statement) -> bool {
    let compact_raw = &statement.compact_raw;
    if contains_any(
        compact_raw,
        &[
            "resolve_entities=true",
            "resolveentities(true)",
            "setexpandentityreferences(true)",
            "load-external-dtd\",true",
            "load-external-dtd',true",
        ],
    ) {
        return true;
    }
    if (compact_raw.contains("external-general-entities")
        || compact_raw.contains("external-parameter-entities"))
        && (compact_raw.contains(",true") || compact_raw.contains("=true"))
    {
        return true;
    }
    let lower_raw = &statement.lower_raw;
    lower_raw.contains("<!entity") && (lower_raw.contains("system") || lower_raw.contains("public"))
}

fn check_weak_hash(statement: &Statement) -> bool {
    if !has_security_context(statement) {
        return false;
    }
    if contains_any(
        &statement.lower_code,
        &["hashlib.md5(", "hashlib.sha1(", "md5::new(", "sha1::new("],
    ) {
        return true;
    }
    for needle in ["createhash(", "messagedigest.getinstance("] {
        if let Some((_code, raw)) = call_segment(statement, needle) {
            let lower = raw.to_ascii_lowercase();
            if lower.contains("md5") || lower.contains("sha1") || lower.contains("sha-1") {
                return true;
            }
        }
    }
    // Bare md5()/sha1() (PHP and similar), excluding method calls.
    for needle in ["md5(", "sha1("] {
        for position in call_positions(&statement.lower_code, needle) {
            if !statement.code[..position].trim_end().ends_with('.') {
                return true;
            }
        }
    }
    false
}

fn check_weak_random(statement: &Statement) -> bool {
    if !has_security_context(statement) {
        return false;
    }
    if identifiers(&statement.lower_code)
        .iter()
        .any(|token| *token == "securerandom" || token.starts_with("secure_random"))
        || statement.lower_code.contains("secrets.")
        || statement.lower_code.contains("crypto.randombytes")
        || statement.lower_code.contains("getrandomvalues")
    {
        return false;
    }
    for needle in [
        "math.random(",
        "random.random(",
        "random.randint(",
        "random.choice(",
        "random.getrandbits(",
        "random.randrange(",
        "mt_rand(",
        "new random(",
        "random.nextint(",
        "random.nextlong(",
    ] {
        if has_call(&statement.lower_code, needle) {
            return true;
        }
    }
    if identifiers(&statement.lower_code).contains(&"insecurerandom")
        && (statement.lower_code.contains(".nextint(")
            || statement.lower_code.contains(".nextlong("))
    {
        return true;
    }
    // Bare rand() (PHP/C) in a security context.
    for position in call_positions(&statement.lower_code, "rand(") {
        if !statement.code[..position].trim_end().ends_with('.') {
            return true;
        }
    }
    false
}

fn check_insecure_cipher(statement: &Statement) -> bool {
    if statement.lower_code.contains("mode_ecb") {
        return true;
    }
    if has_call(&statement.lower_code, "createcipher(") {
        return true;
    }
    if contains_any(&statement.lower_code, &["des.new(", "arc4.new("]) {
        return true;
    }
    let lower_raw = &statement.lower_raw;
    let cipher_context = contains_any(
        &statement.lower_code,
        &["cipher", "aes", "getinstance", "createcipheriv"],
    );
    cipher_context
        && contains_any(
            lower_raw,
            &[
                "-ecb",
                "/ecb",
                "\"des-",
                "'des-",
                "\"des/",
                "'des/",
                "\"des\"",
                "'des'",
                "\"rc4",
                "'rc4",
                "\"aes/ecb",
                "\"aes\"",
                "'aes'",
                "desede",
            ],
        )
}

fn literal_contents(raw: &str) -> Vec<String> {
    let bytes = raw.as_bytes();
    let mut literals = Vec::new();
    let mut index = 0;
    while index < bytes.len() {
        let byte = bytes[index];
        if matches!(byte, b'"' | b'\'' | b'`') {
            let quote = byte;
            let mut content = String::new();
            index += 1;
            while index < bytes.len() {
                let current = bytes[index];
                if current == b'\\' && index + 1 < bytes.len() {
                    content.push(current as char);
                    content.push(bytes[index + 1] as char);
                    index += 2;
                    continue;
                }
                if current == quote {
                    break;
                }
                content.push(current as char);
                index += 1;
            }
            literals.push(content);
        }
        index += 1;
    }
    literals
}

fn has_nested_quantifier(pattern: &str) -> bool {
    let bytes = pattern.as_bytes();
    // Stack of "group contains a quantified atom" flags.
    let mut groups: Vec<bool> = Vec::new();
    let mut in_class = false;
    let mut index = 0;
    while index < bytes.len() {
        let byte = bytes[index];
        match byte {
            b'\\' => {
                index += 2;
                continue;
            }
            b'[' => in_class = true,
            b']' => in_class = false,
            b'(' if !in_class => groups.push(false),
            b')' if !in_class => {
                if let Some(inside_quantified) = groups.pop() {
                    let next = bytes.get(index + 1).copied();
                    let group_quantified = matches!(next, Some(b'+') | Some(b'*'))
                        || (next == Some(b'{')
                            && bytes
                                .get(index + 2)
                                .is_some_and(|digit| digit.is_ascii_digit()));
                    if inside_quantified && group_quantified {
                        return true;
                    }
                    if inside_quantified {
                        if let Some(parent) = groups.last_mut() {
                            *parent = true;
                        }
                    }
                }
            }
            b'+' | b'*' if !in_class => {
                if let Some(top) = groups.last_mut() {
                    *top = true;
                }
            }
            b'?' if !in_class && index > 0 && bytes[index - 1] != b'(' => {
                // Quantifier, not group syntax such as (?:...) or (?=...).
                if let Some(top) = groups.last_mut() {
                    *top = true;
                }
            }
            b'{' if !in_class
                && bytes
                    .get(index + 1)
                    .is_some_and(|digit| digit.is_ascii_digit()) =>
            {
                if let Some(top) = groups.last_mut() {
                    *top = true;
                }
            }
            _ => {}
        }
        index += 1;
    }
    false
}

fn check_catastrophic_regex(statement: &Statement) -> bool {
    let regex_context = contains_any(
        &statement.lower_code,
        &[
            "re.compile(",
            "re.search(",
            "re.match(",
            "re.fullmatch(",
            "regexp(",
            "pattern.compile(",
            "regexp.mustcompile(",
            "regexp.compile(",
            "preg_match(",
            "preg_replace(",
        ],
    );
    if !regex_context {
        return false;
    }
    literal_contents(&statement.raw)
        .iter()
        .any(|literal| has_nested_quantifier(literal))
}

fn check_unbounded_request_body(statement: &Statement, context: &FileContext) -> bool {
    if context.has_body_limit {
        return false;
    }
    let lower = &statement.lower_code;
    if (lower.contains("io.readall(") || lower.contains("ioutil.readall("))
        && lower.contains(".body")
    {
        return true;
    }
    if lower.contains("request.get_data(") || lower.contains("request.stream.read(") {
        return true;
    }
    false
}

fn check_unsafe_archive_extraction(statement: &Statement) -> bool {
    let extraction = has_call(&statement.lower_code, "extractall(")
        || statement.lower_code.contains(".extractall(")
        || has_call(&statement.lower_code, "unpack_archive(");
    if !extraction {
        return false;
    }
    if statement.compact_code.contains("filter=")
        || identifiers(&statement.lower_code).iter().any(|token| {
            matches!(*token, "safe_members" | "data_filter") || token.starts_with("validated")
        })
    {
        return false;
    }
    true
}

/// File-level CORS check: a wildcard origin and credentialed requests must
/// appear within a small line window, so unrelated public and credentialed
/// configurations in one file are not conflated.
fn check_cors(uncommented: &str, findings: &mut Vec<ScanFinding>) {
    let lines: Vec<String> = uncommented
        .lines()
        .map(|line| line.to_ascii_lowercase())
        .collect();
    let wildcard_line = |line: &str| {
        line.contains('*')
            && (line.contains("access-control-allow-origin")
                || line.contains("allow_origins")
                || line.contains("allow-origin")
                || (line.contains("origin") && line.contains("cors"))
                || line.contains("origin:\"*\"")
                || line.contains("origin:'*'")
                || line.contains("origin: \"*\"")
                || line.contains("origin: '*'")
                || line.contains("origin=\"*\"")
                || line.contains("origin='*'"))
    };
    let credentials_line = |line: &str| {
        let compact_line = compact(line);
        compact_line.contains("access-control-allow-credentials\":\"true\"")
            || compact_line.contains("access-control-allow-credentials\":true")
            || compact_line.contains("allow_credentials=true")
            || compact_line.contains("allow_credentials:true")
            || compact_line.contains("credentials:true")
            || compact_line.contains("supports_credentials=true")
            || compact_line.contains("supports_credentials:true")
    };
    let origin_context = |line: &str| {
        line.contains("access-control-allow-origin")
            || line.contains("allow_origins")
            || line.contains("allow-origin")
            || (line.contains("origin") && line.contains("cors"))
    };
    for (index, line) in lines.iter().enumerate() {
        // A wildcard on its own line inside a multiline allow_origins list
        // counts when an origin marker appears in the surrounding window.
        let trimmed = line.trim().trim_end_matches(',');
        let standalone_wildcard = matches!(trimmed, "\"*\"" | "'*'");
        if !wildcard_line(line) && !standalone_wildcard {
            continue;
        }
        let start = index.saturating_sub(8);
        let end = (index + 9).min(lines.len());
        let window = &lines[start..end];
        if standalone_wildcard && !window.iter().any(|nearby| origin_context(nearby)) {
            continue;
        }
        if window.iter().any(|nearby| credentials_line(nearby)) {
            findings.push(finding(
                "permissive-cors-credentials",
                index + 1,
                "wildcard CORS origin is combined with credentialed requests; \
                 restrict the origin to an explicit allowlist",
            ));
            return;
        }
    }
}

pub fn scan_security_rules(
    masked: &str,
    uncommented: &str,
    python: bool,
    javascript: bool,
    statements: Vec<(usize, usize, usize, usize, usize)>,
) -> Vec<ScanFinding> {
    let lower_uncommented = uncommented.to_ascii_lowercase();
    let context = FileContext {
        python,
        javascript,
        has_body_limit: contains_any(
            &lower_uncommented,
            &[
                "limitreader",
                "maxbytesreader",
                "max_content_length",
                "maxcontentlength",
                "max_body",
                "body_limit",
            ],
        ),
        has_object_input_filter: lower_uncommented.contains("objectinputfilter"),
    };
    let mut findings: Vec<ScanFinding> = Vec::new();
    check_cors(uncommented, &mut findings);
    'statements: for (line, start, end, _physical_start, _indent) in statements {
        if findings.len() >= MAX_RULE_FINDINGS {
            findings.push(ScanFinding {
                severity: "medium",
                line,
                message: "security-rules scan incomplete: finding limit reached, \
                          so remaining statements were not analyzed"
                    .to_owned(),
            });
            break;
        }
        let code = masked[start..end].replace('\n', " ");
        let raw = uncommented[start..end].replace('\n', " ");
        if code.trim().is_empty() && raw.trim().is_empty() {
            continue;
        }
        let lower_code = code.to_ascii_lowercase();
        let lower_raw = raw.to_ascii_lowercase();
        let statement = Statement {
            compact_code: compact(&lower_code),
            compact_raw: compact(&lower_raw),
            code,
            raw,
            lower_code,
            lower_raw,
        };
        let checks: &[(&str, bool, &str)] = &[
            (
                "sql-injection",
                check_sql_injection(&statement),
                "SQL text is built from a runtime value instead of bound parameters",
            ),
            (
                "command-injection",
                check_command_injection(&statement, &context),
                "a runtime value reaches a shell execution sink",
            ),
            (
                "code-injection",
                check_code_injection(&statement, &context),
                "a runtime value reaches a code-evaluation sink",
            ),
            (
                "hardcoded-secret",
                check_hardcoded_secret(&statement),
                "a secret-named variable is assigned a literal credential; \
                 load it from the environment or a secret manager and rotate it",
            ),
            (
                "tls-verification-disabled",
                check_tls_verification_disabled(&statement),
                "TLS certificate verification is disabled",
            ),
            (
                "jwt-verification-disabled",
                check_jwt_verification_disabled(&statement),
                "JWT signature verification is disabled",
            ),
            (
                "allow-any-authorization",
                check_allow_any_authorization(&statement),
                "this endpoint explicitly allows unauthenticated access; \
                 verify that public access is intended",
            ),
            (
                "open-redirect",
                check_open_redirect(&statement),
                "the redirect target comes directly from request input without \
                 an allowlist check",
            ),
            (
                "xss-raw-html-sink",
                check_xss_raw_html_sink(&statement),
                "dynamic HTML reaches a raw HTML sink without a sanitizer",
            ),
            (
                "xss-autoescape-disabled",
                check_xss_autoescape_disabled(&statement),
                "template autoescaping is disabled or dynamic content is marked safe",
            ),
            (
                "unsafe-deserialization",
                check_unsafe_deserialization(&statement, &context),
                "an unsafe deserializer can execute code or construct arbitrary \
                 objects from untrusted data",
            ),
            (
                "xxe-entity-resolution",
                check_xxe_entity_resolution(&statement),
                "XML external entity resolution is enabled",
            ),
            (
                "ssrf-request-url",
                check_ssrf_request_url(&statement),
                "the server-side request URL comes directly from request input \
                 without a host allowlist check",
            ),
            (
                "weak-hash-security-context",
                check_weak_hash(&statement),
                "MD5 or SHA-1 is used for a password, token, or credential value",
            ),
            (
                "weak-random-security-context",
                check_weak_random(&statement),
                "a non-cryptographic PRNG generates a security-sensitive value",
            ),
            (
                "insecure-cipher",
                check_insecure_cipher(&statement),
                "ECB mode, DES, RC4, or deprecated createCipher is used",
            ),
            (
                "catastrophic-regex",
                check_catastrophic_regex(&statement),
                "the regular expression contains a nested quantifier prone to \
                 catastrophic backtracking",
            ),
            (
                "unbounded-request-body",
                check_unbounded_request_body(&statement, &context),
                "the request body is read fully with no size limit in this source",
            ),
            (
                "unsafe-archive-extraction",
                check_unsafe_archive_extraction(&statement),
                "the archive is extracted without a data filter or validated \
                 member list (path traversal and decompression-bomb risk)",
            ),
        ];
        for (rule_id, matched, detail) in checks {
            if *matched && findings.len() >= MAX_RULE_FINDINGS {
                findings.push(ScanFinding {
                    severity: "medium",
                    line,
                    message: "security-rules scan incomplete: finding limit reached, \
                              so remaining statements were not analyzed"
                        .to_owned(),
                });
                break 'statements;
            }
            if *matched
                && !findings
                    .iter()
                    .any(|existing| existing.line == line && existing.message.starts_with(rule_id))
            {
                findings.push(finding(rule_id, line, detail));
            }
        }
    }
    findings
}

#[cfg(test)]
mod tests {
    use super::*;

    fn rule_ids(source: &str) -> Vec<String> {
        crate::scan_source(source)
            .iter()
            .map(|finding| {
                finding
                    .message
                    .split(':')
                    .next()
                    .unwrap_or_default()
                    .to_owned()
            })
            .collect()
    }

    fn assert_rule(source: &str, rule_id: &str) {
        let findings = crate::scan_source(source);
        assert!(
            findings
                .iter()
                .any(|finding| finding.message.starts_with(&format!("{rule_id}:"))),
            "expected {rule_id} for {source:?}, got {findings:?}"
        );
    }

    fn assert_no_rule(source: &str, rule_id: &str) {
        let findings = crate::scan_source(source);
        assert!(
            !findings
                .iter()
                .any(|finding| finding.message.starts_with(&format!("{rule_id}:"))),
            "unexpected {rule_id} for {source:?}, got {findings:?}"
        );
    }

    #[test]
    fn catalog_has_twenty_rules_across_eight_categories() {
        assert_eq!(RULES.len(), 20);
        let mut ids: Vec<&str> = RULES.iter().map(|rule| rule.id).collect();
        ids.sort_unstable();
        ids.dedup();
        assert_eq!(ids.len(), 20, "rule ids must be unique");
        let mut categories: Vec<&str> = RULES.iter().map(|rule| rule.category).collect();
        categories.sort_unstable();
        categories.dedup();
        assert_eq!(
            categories,
            [
                "access-control",
                "auth",
                "crypto",
                "deserialization",
                "dos",
                "injection",
                "ssrf",
                "xss"
            ]
        );
    }

    #[test]
    fn injection_rules_positive_and_trap() {
        assert_rule(
            "def f(cursor, user_id):\n    cursor.execute(f\"SELECT * FROM users WHERE id = {user_id}\")\n",
            "sql-injection",
        );
        assert_rule(
            "db.query(`SELECT * FROM users WHERE id = ${id}`);\n",
            "sql-injection",
        );
        assert_no_rule(
            "def f(cursor, user_id):\n    cursor.execute(\"SELECT * FROM users WHERE id = ?\", (user_id,))\n",
            "sql-injection",
        );
        assert_no_rule(
            "rows = User.query.filter_by(name=name).all()\n",
            "sql-injection",
        );

        assert_rule(
            "import os\ndef f(name):\n    os.system(\"ls \" + name)\n",
            "command-injection",
        );
        assert_rule(
            "import subprocess\ndef f(cmd):\n    subprocess.run(cmd, shell=True)\n",
            "command-injection",
        );
        assert_no_rule(
            "import subprocess\ndef f(branch):\n    subprocess.run([\"git\", \"status\", branch], shell=False)\n",
            "command-injection",
        );
        assert_no_rule(
            "const { execFile } = require(\"child_process\");\nexecFile(\"git\", [\"status\", branch]);\n",
            "command-injection",
        );
        assert_rule(
            "const { spawn } = require(\"child_process\");\nspawn(\"git\", [branch], { shell: true });\n",
            "command-injection",
        );
        assert_no_rule(
            "const { spawn } = require(\"child_process\");\nspawn(\"git\", [\"status\"], { shell: true });\n",
            "command-injection",
        );

        assert_rule(
            "def f(user_code):\n    return eval(user_code)\n",
            "code-injection",
        );
        assert_rule("const run = new Function(userCode);\n", "code-injection");
        assert_no_rule(
            "import ast\ndef f(text):\n    return ast.literal_eval(text)\n",
            "code-injection",
        );
        assert_no_rule("const value = JSON.parse(text);\n", "code-injection");
    }

    #[test]
    fn auth_rules_positive_and_trap() {
        // Built from fragments so no literal credential sits in this file.
        let secret_source = format!("api_key = \"{}{}\"\n", "Zx9Qw8Er7Ty6", "Ui5Op4As3Df2");
        assert_rule(&secret_source, "hardcoded-secret");
        let findings = crate::scan_source(&secret_source);
        assert!(
            findings
                .iter()
                .all(|finding| !finding.message.contains("Zx9Qw8")),
            "finding must never echo the credential: {findings:?}"
        );
        assert_no_rule(
            "import os\napi_key = os.environ[\"API_KEY\"]\n",
            "hardcoded-secret",
        );
        assert_no_rule("password = \"changeme-please\"\n", "hardcoded-secret");
        assert_no_rule("token_type = \"Bearer token value\"\n", "hardcoded-secret");
        assert_no_rule(
            "secret = \"load this from the secret manager\"\n",
            "hardcoded-secret",
        );
        let fallback_source = format!(
            "import os\napi_key = os.getenv(\"API_KEY\", \"{}{}\")\n",
            "Zx9Qw8Er7Ty6", "Ui5Op4As3Df2"
        );
        assert_rule(&fallback_source, "hardcoded-secret");

        assert_rule(
            "import requests\ndef f(url):\n    return requests.get(url, verify=False)\n",
            "tls-verification-disabled",
        );
        assert_rule(
            "const agent = new https.Agent({ rejectUnauthorized: false });\n",
            "tls-verification-disabled",
        );
        assert_no_rule(
            "import requests\ndef f(url):\n    return requests.get(url, verify=True)\n",
            "tls-verification-disabled",
        );
        assert_no_rule(
            "const agent = new https.Agent({ rejectUnauthorized: true });\n",
            "tls-verification-disabled",
        );

        assert_rule(
            "import jwt\ndef f(token):\n    return jwt.decode(token, options={\"verify_signature\": False})\n",
            "jwt-verification-disabled",
        );
        assert_no_rule(
            "import jwt\ndef f(token, key):\n    return jwt.decode(token, key, algorithms=[\"HS256\"])\n",
            "jwt-verification-disabled",
        );
        // JWT verify=False is not double-reported as a TLS finding.
        assert_no_rule(
            "import jwt\ndef f(token):\n    return jwt.decode(token, verify=False)\n",
            "tls-verification-disabled",
        );
    }

    #[test]
    fn access_control_rules_positive_and_trap() {
        assert_rule(
            "const cors = require(\"cors\");\napp.use(cors({ origin: \"*\", credentials: true }));\n",
            "permissive-cors-credentials",
        );
        assert_rule(
            "app.add_middleware(CORSMiddleware, allow_origins=[\"*\"], allow_credentials=True)\n",
            "permissive-cors-credentials",
        );
        assert_no_rule(
            "const cors = require(\"cors\");\napp.use(cors({ origin: \"https://app.example.com\", credentials: true }));\n",
            "permissive-cors-credentials",
        );
        assert_no_rule(
            "const cors = require(\"cors\");\napp.use(cors({ origin: \"*\" }));\n",
            "permissive-cors-credentials",
        );

        assert_rule(
            "class View(APIView):\n    permission_classes = [AllowAny]\n",
            "allow-any-authorization",
        );
        assert_rule(
            "http.authorizeHttpRequests(auth -> auth.requestMatchers(\"/**\").permitAll());\n",
            "allow-any-authorization",
        );
        assert_no_rule(
            "class View(APIView):\n    permission_classes = [IsAuthenticated]\n",
            "allow-any-authorization",
        );
        assert_no_rule(
            "http.authorizeHttpRequests(auth -> auth.requestMatchers(\"/health\").permitAll());\n",
            "allow-any-authorization",
        );

        assert_rule(
            "def f(request):\n    return redirect(request.args.get(\"next\"))\n",
            "open-redirect",
        );
        assert_no_rule(
            "def f(request):\n    return redirect(\"/dashboard\")\n",
            "open-redirect",
        );
        assert_no_rule(
            "def f(request):\n    return redirect(validated_next_url)\n",
            "open-redirect",
        );
    }

    #[test]
    fn xss_rules_positive_and_trap() {
        assert_rule("element.innerHTML = userHtml;\n", "xss-raw-html-sink");
        assert_rule(
            "const view = <div dangerouslySetInnerHTML={{ __html: userHtml }} />;\n",
            "xss-raw-html-sink",
        );
        assert_no_rule("element.textContent = userHtml;\n", "xss-raw-html-sink");
        assert_no_rule(
            "element.innerHTML = DOMPurify.sanitize(userHtml);\n",
            "xss-raw-html-sink",
        );
        assert_no_rule(
            "element.innerHTML = \"<b>static</b>\";\n",
            "xss-raw-html-sink",
        );

        assert_rule(
            "from django.utils.safestring import mark_safe\ndef f(bio):\n    return mark_safe(bio)\n",
            "xss-autoescape-disabled",
        );
        assert_rule(
            "env = Environment(loader=loader, autoescape=False)\n",
            "xss-autoescape-disabled",
        );
        assert_no_rule(
            "from django.utils.safestring import mark_safe\ndef f():\n    return mark_safe(\"<b>ok</b>\")\n",
            "xss-autoescape-disabled",
        );
        assert_no_rule(
            "env = Environment(loader=loader, autoescape=True)\n",
            "xss-autoescape-disabled",
        );
    }

    #[test]
    fn deserialization_rules_positive_and_trap() {
        assert_rule(
            "import pickle\ndef f(blob):\n    return pickle.loads(blob)\n",
            "unsafe-deserialization",
        );
        assert_rule(
            "import yaml\ndef f(text):\n    return yaml.load(text)\n",
            "unsafe-deserialization",
        );
        assert_rule(
            "import torch\ndef f(path):\n    return torch.load(path)\n",
            "unsafe-deserialization",
        );
        assert_no_rule(
            "import yaml\ndef f(text):\n    return yaml.safe_load(text)\n",
            "unsafe-deserialization",
        );
        assert_no_rule(
            "import json\ndef f(text):\n    return json.loads(text)\n",
            "unsafe-deserialization",
        );
        assert_no_rule(
            "import torch\ndef f(path):\n    return torch.load(path, weights_only=True)\n",
            "unsafe-deserialization",
        );

        assert_rule(
            "from lxml import etree\nparser = etree.XMLParser(resolve_entities=True)\n",
            "xxe-entity-resolution",
        );
        assert_no_rule(
            "from lxml import etree\nparser = etree.XMLParser(resolve_entities=False)\n",
            "xxe-entity-resolution",
        );
        assert_no_rule(
            "from defusedxml import ElementTree\nroot = ElementTree.fromstring(data)\n",
            "xxe-entity-resolution",
        );
    }

    #[test]
    fn ssrf_rule_positive_and_trap() {
        assert_rule(
            "import requests\ndef f(request):\n    return requests.get(request.args.get(\"url\"))\n",
            "ssrf-request-url",
        );
        assert_rule(
            "const response = await fetch(req.query.url);\n",
            "ssrf-request-url",
        );
        assert_no_rule(
            "import requests\ndef f():\n    return requests.get(\"https://api.example.com/status\")\n",
            "ssrf-request-url",
        );
        assert_no_rule(
            "const response = await fetch(validatedUrl);\n",
            "ssrf-request-url",
        );
        // Request input in query parameters is not the request URL.
        assert_no_rule(
            "import requests\ndef f(request):\n    return requests.get(\"https://api.example.com/search\", params=request.args)\n",
            "ssrf-request-url",
        );
    }

    #[test]
    fn crypto_rules_positive_and_trap() {
        assert_rule(
            "import hashlib\ndef f(password):\n    return hashlib.md5(password.encode()).hexdigest()\n",
            "weak-hash-security-context",
        );
        assert_rule(
            "const tokenHash = crypto.createHash(\"sha1\").update(token).digest(\"hex\");\n",
            "weak-hash-security-context",
        );
        assert_no_rule(
            "import hashlib\ndef f(file_bytes):\n    return hashlib.md5(file_bytes).hexdigest()\n",
            "weak-hash-security-context",
        );
        assert_no_rule(
            "import bcrypt\ndef f(password):\n    return bcrypt.hashpw(password, bcrypt.gensalt())\n",
            "weak-hash-security-context",
        );

        assert_rule(
            "const sessionToken = Math.random().toString(36);\n",
            "weak-random-security-context",
        );
        assert_rule(
            "import random\ndef f():\n    otp = random.randint(100000, 999999)\n    return otp\n",
            "weak-random-security-context",
        );
        assert_no_rule(
            "const jitterMs = Math.random() * 100;\n",
            "weak-random-security-context",
        );
        assert_no_rule(
            "const sessionToken = crypto.randomBytes(32).toString(\"hex\");\n",
            "weak-random-security-context",
        );

        assert_rule(
            "const cipher = crypto.createCipheriv(\"aes-128-ecb\", key, null);\n",
            "insecure-cipher",
        );
        assert_rule(
            "from Crypto.Cipher import AES\ncipher = AES.new(key, AES.MODE_ECB)\n",
            "insecure-cipher",
        );
        assert_no_rule(
            "const cipher = crypto.createCipheriv(\"aes-256-gcm\", key, iv);\n",
            "insecure-cipher",
        );
        assert_no_rule(
            "from Crypto.Cipher import AES\ncipher = AES.new(key, AES.MODE_GCM)\n",
            "insecure-cipher",
        );
    }

    #[test]
    fn dos_rules_positive_and_trap() {
        assert_rule(
            "import re\npattern = re.compile(r\"^(\\w+\\s?)*$\")\n",
            "catastrophic-regex",
        );
        assert_rule(
            "const pattern = new RegExp(\"(a+)+$\");\n",
            "catastrophic-regex",
        );
        assert_no_rule(
            "import re\npattern = re.compile(r\"^(\\w+)$\")\n",
            "catastrophic-regex",
        );
        assert_no_rule(
            "const total = (price + tax) * count;\n",
            "catastrophic-regex",
        );

        assert_rule(
            "package main\nfunc handler(w http.ResponseWriter, r *http.Request) {\n    body, _ := io.ReadAll(r.Body)\n    _ = body\n}\n",
            "unbounded-request-body",
        );
        assert_no_rule(
            "package main\nfunc handler(w http.ResponseWriter, r *http.Request) {\n    body, _ := io.ReadAll(io.LimitReader(r.Body, 1048576))\n    _ = body\n}\n",
            "unbounded-request-body",
        );

        assert_rule(
            "import tarfile\ndef f(path, dest):\n    tarfile.open(path).extractall(dest)\n",
            "unsafe-archive-extraction",
        );
        assert_no_rule(
            "import tarfile\ndef f(path, dest):\n    tarfile.open(path).extractall(dest, filter=\"data\")\n",
            "unsafe-archive-extraction",
        );
    }

    #[test]
    fn comments_and_string_literals_are_not_scanned_as_code() {
        let source = "const label = \"eval(userCode)\";\n// element.innerHTML = userHtml;\nconst note = \"pickle.loads(blob)\";\n";
        assert_no_rule(source, "code-injection");
        assert_no_rule(source, "xss-raw-html-sink");
        assert_no_rule(source, "unsafe-deserialization");
    }

    #[test]
    fn multiline_statements_are_scanned() {
        assert_rule(
            "import subprocess\ndef f(cmd):\n    subprocess.run(\n        cmd,\n        shell=True,\n    )\n",
            "command-injection",
        );
        assert_rule(
            "import jwt\ndef f(token):\n    return jwt.decode(\n        token,\n        options={\"verify_signature\": False},\n    )\n",
            "jwt-verification-disabled",
        );
    }

    #[test]
    fn scan_source_combines_path_traversal_and_rules_sorted_by_line() {
        let source = "import os\ndef f(args, user_code):\n    value = eval(user_code)\n    open(args.output, \"w\")\n";
        let findings = crate::scan_source(source);
        assert!(
            findings
                .iter()
                .any(|finding| finding.message.starts_with("code-injection:")),
            "{findings:?}"
        );
        assert!(
            findings
                .iter()
                .any(|finding| finding.message.contains("path traversal")),
            "{findings:?}"
        );
        let lines: Vec<usize> = findings.iter().map(|finding| finding.line).collect();
        let mut sorted = lines.clone();
        sorted.sort_unstable();
        assert_eq!(lines, sorted);
        assert_eq!(rule_ids(source).len(), findings.len());
    }

    #[test]
    fn review_regressions_substring_traps_and_assignment_forms() {
        // Sanitizer/loader/validated substrings must not match their
        // negated forms.
        assert_rule(
            "element.innerHTML = unsanitizedHtml;\n",
            "xss-raw-html-sink",
        );
        assert_rule(
            "import yaml\ndef f(text):\n    return yaml.load(text, Loader=yaml.UnsafeLoader)\n",
            "unsafe-deserialization",
        );
        assert_rule(
            "import tarfile\ndef f(path, dest):\n    tarfile.open(path).extractall(dest, members=unvalidated_members)\n",
            "unsafe-archive-extraction",
        );
        assert_rule(
            "const sessionToken = insecureRandom.nextInt();\n",
            "weak-random-security-context",
        );
        // := and annotated secret assignments.
        let go_source = format!(
            "package main\nfunc f() {{\n    apiKey := \"{}{}\"\n    _ = apiKey\n}}\n",
            "Zx9Qw8Er7Ty6", "Ui5Op4As3Df2"
        );
        assert_rule(&go_source, "hardcoded-secret");
        let annotated_source = format!("api_key: str = \"{}{}\"\n", "Zx9Qw8Er7Ty6", "Ui5Op4As3Df2");
        assert_rule(&annotated_source, "hardcoded-secret");
        // Nested ? quantifier and Unicode identifiers.
        assert_rule(
            "import re\npattern = re.compile(r\"^(\\w?\\s?)*$\")\n",
            "catastrophic-regex",
        );
        assert_rule(
            "def f(caf\u{e9}):\n    return eval(caf\u{e9})\n",
            "code-injection",
        );
        // A later bare exec in the same statement is still examined.
        assert_rule(
            "const pattern = /x/;\npattern.exec(text), exec(userCmd);\n",
            "command-injection",
        );
    }

    #[test]
    fn review_regressions_round_two() {
        let camel_source = format!(
            "const accessToken = \"{}{}\";\n",
            "Zx9Qw8Er7Ty6", "Ui5Op4As3Df2"
        );
        assert_rule(&camel_source, "hardcoded-secret");
        assert_rule(
            "element.innerHTML = DOMPurify.sanitize(safeHtml) + userHtml;\n",
            "xss-raw-html-sink",
        );
        assert_no_rule(
            "element.innerHTML = DOMPurify.sanitize(userHtml);\n",
            "xss-raw-html-sink",
        );
        assert_rule(
            "app.add_middleware(\n    CORSMiddleware,\n    allow_origins=[\n        \"*\",\n    ],\n    allow_credentials=True,\n)\n",
            "permissive-cors-credentials",
        );
        assert_no_rule(
            "app.add_middleware(\n    CORSMiddleware,\n    allow_origins=[\n        \"https://app.example.com\",\n    ],\n    allow_credentials=True,\n)\n",
            "permissive-cors-credentials",
        );
        assert_rule(
            "def f(user_code):\n    return eval (user_code)\n",
            "code-injection",
        );
        assert_rule(
            "import os\ndef f(name):\n    os . system (\"ls \" + name)\n",
            "command-injection",
        );
        assert_no_rule(
            "def f(cursor, user_id):\n    cursor.execute(r\"SELECT * FROM users WHERE id = ?\", (user_id,))\n",
            "sql-injection",
        );
        assert_no_rule(
            "import subprocess\ndef f(workdir):\n    subprocess.run(\"ls -la\", shell=True, cwd=workdir)\n",
            "command-injection",
        );
        assert_no_rule(
            "var pb = new ProcessBuilder(\"sh\", \"-c\", \"ls -la\");\n",
            "command-injection",
        );
        assert_rule(
            "var pb = new ProcessBuilder(\"sh\", \"-c\", userCmd);\n",
            "command-injection",
        );
        assert_rule(
            "command = \"curl -ks https://api.example.com/status\"\n",
            "tls-verification-disabled",
        );
        assert_no_rule(
            "command = \"curl -s https://api.example.com/status\"\n",
            "tls-verification-disabled",
        );
        assert_rule(
            "<div>{{ user_bio | safe }}</div>\n",
            "xss-autoescape-disabled",
        );
        assert_rule(
            "element.insertAdjacentHTML(positionFor(a, b), userHtml);\n",
            "xss-raw-html-sink",
        );
    }

    #[test]
    fn rule_finding_cap_is_enforced_with_incomplete_finding() {
        let source = "value = eval(user_code)\n".repeat(250);
        let findings = crate::scan_source(&source);
        let rule_findings = findings
            .iter()
            .filter(|finding| finding.message.starts_with("code-injection:"))
            .count();
        assert_eq!(rule_findings, MAX_RULE_FINDINGS);
        assert!(
            findings
                .iter()
                .any(|finding| finding.message.contains("scan incomplete")),
            "{findings:?}"
        );
    }

    #[test]
    fn benign_large_source_scans_fast_with_no_findings() {
        let mut source = String::new();
        for index in 0..5000 {
            source.push_str(&format!("const value{index} = compute({index});\n"));
        }
        let start = std::time::Instant::now();
        let findings = crate::scan_source(&source);
        assert!(
            start.elapsed() < std::time::Duration::from_secs(2),
            "scan took too long: {:?}",
            start.elapsed()
        );
        assert!(findings.is_empty(), "{findings:?}");
    }
}
