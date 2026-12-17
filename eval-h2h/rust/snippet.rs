//! Renders short previews of commit subjects in the dashboard.

pub const DEFAULT_PREVIEW_CHARS: usize = 60;

/// Returns at most `max_chars` characters of `text`.
pub fn preview(text: &str, max_chars: usize) -> &str {
    if text.chars().count() <= max_chars {
        return text;
    }
    &text[..max_chars]
}
