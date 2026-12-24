use regex::Regex;
use serde_json::{json, Value};
use std::{collections::BTreeMap, io};
mod sandbox;

fn tokens(text: &str) -> impl Iterator<Item = String> + '_ {
    text.split(|c: char| !c.is_alphanumeric())
        .filter(|s| !s.is_empty())
        .map(str::to_lowercase)
}
fn embed(text: &str) -> BTreeMap<String, f64> {
    let mut v = BTreeMap::new();
    for word in tokens(text) {
        *v.entry(word).or_insert(0.0_f64) += 1.0;
    }
    let norm = v.values().map(|x| x * x).sum::<f64>().sqrt();
    for n in v.values_mut() {
        *n /= norm;
    }
    v
}
fn index(text: &str) -> Value {
    let words: Vec<_> = text.split_whitespace().collect();
    let mut chunks = vec![];
    for start in (0..words.len()).step_by(144) {
        let end = (start + 168).min(words.len());
        let part = words[start..end].join(" ");
        chunks.push(json!({"offset":start,"text":part,"vector":embed(&part)}));
        if end == words.len() {
            break;
        }
    }
    json!(chunks)
}
fn search(input: &Value) -> Value {
    let q = embed(input["query"].as_str().unwrap());
    let mut hits = vec![];
    for (source, chunks) in input["docs"].as_object().unwrap() {
        for chunk in chunks.as_array().unwrap() {
            let score = q
                .iter()
                .map(|(k, v)| v * chunk["vector"][k].as_f64().unwrap_or_default())
                .sum::<f64>();
            if score > 0.0 {
                hits.push(json!({"source":source,"offset":chunk["offset"],"text":chunk["text"],"score":score}));
            }
        }
    }
    hits.sort_by(|a, b| {
        b["score"]
            .as_f64()
            .unwrap()
            .total_cmp(&a["score"].as_f64().unwrap())
    });
    hits.truncate(4);
    json!(hits)
}
fn clean(input: &Value) -> Value {
    let masks = [
        (Regex::new(r"(?i)bearer\s+[^\s,]+").unwrap(), "[CREDENTIAL]"),
        (
            Regex::new(r"(?i)[\w.+%-]+@[\w.-]+\.\w+").unwrap(),
            "[EMAIL]",
        ),
        (Regex::new(r"\b(?:\d{1,3}\.){3}\d{1,3}\b").unwrap(), "[IP]"),
        (Regex::new(r"\+?\d[\d ().-]{7,}\d").unwrap(), "[PHONE]"),
    ];
    let mut events = input.clone();
    for event in events.as_array_mut().unwrap() {
        let mut s = event["message"].as_str().unwrap().to_owned();
        for (re, label) in &masks {
            s = re.replace_all(&s, *label).into_owned();
        }
        let n = event["tokens"].as_u64().unwrap();
        let ms = event["latency_ms"].as_u64().unwrap();
        event["message"] = json!(s);
        event["anomaly"] = json!(n > 8192 || ms > 5000);
    }
    events
}
fn main() {
    let input: Value = serde_json::from_reader(io::stdin().lock()).expect("invalid worker request");
    let result = match std::env::args().nth(1).as_deref() {
        Some("index") => index(input.as_str().unwrap()),
        Some("search") => search(&input),
        Some("clean") => clean(&input),
        Some("run") => sandbox::execute(&input),
        _ => std::process::exit(2),
    };
    serde_json::to_writer(io::stdout().lock(), &result).unwrap();
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn overlap() {
        let a = index(&"cat ".repeat(180));
        assert_eq!(a[1]["offset"], 144);
        assert_eq!(a.as_array().unwrap().len(), 2);
    }
    #[test]
    fn ranking() {
        let docs = json!({"a":index("cat food"),"b":index("CAT")});
        let r = search(&json!({"query":"cat","docs":docs}));
        assert_eq!(r[0]["source"], "b");
    }
    #[test]
    fn masking() {
        let r = clean(
            &json!([{"message":"user@site.com 10.0.0.1 +1 800 555 1234 Bearer abc","tokens":9000,"latency_ms":1}]),
        );
        assert_eq!(r[0]["message"], "[EMAIL] [IP] [PHONE] [CREDENTIAL]");
        assert_eq!(r[0]["anomaly"], true);
    }
}
