use urlpattern::{UrlPattern, UrlPatternInit, UrlPatternMatchInput};

// The HTTP plugin's scope module is private. Match its documented URLPattern
// constructor and default-query behavior using the same locked parser version.
// This tests configuration semantics; native HTTP QA tests the actual plugin.
fn pattern(value: &str) -> UrlPattern {
    let mut init = UrlPatternInit::parse_constructor_string::<regex::Regex>(value, None).unwrap();
    if init.search.as_ref().map(|p| p.is_empty()).unwrap_or(true) {
        init.search = Some("*".into());
    }
    UrlPattern::parse(init, Default::default()).unwrap()
}

#[test]
fn authentication_http_scope_allows_only_the_intended_endpoints() {
    let capability: serde_json::Value =
        serde_json::from_str(include_str!("../capabilities/main.json")).unwrap();
    let http = capability["permissions"]
        .as_array()
        .unwrap()
        .iter()
        .find(|permission| permission["identifier"] == "http:default")
        .unwrap();
    let entries: Vec<UrlPattern> = http["allow"]
        .as_array()
        .unwrap()
        .iter()
        .map(|entry| pattern(entry["url"].as_str().unwrap()))
        .collect();
    let allowed = |value: &str| {
        let input = UrlPatternMatchInput::Url(url::Url::parse(value).unwrap());
        entries
            .iter()
            .any(|entry| entry.test(input.clone()).unwrap())
    };

    for endpoint in [
        "https://identitytoolkit.googleapis.com/v1/accounts:signInWithPassword?key=public-web-key",
        "http://127.0.0.1:8080/v1/auth/firebase/exchange",
        "http://127.0.0.1:8080/v1/auth/refresh",
    ] {
        assert!(
            allowed(endpoint),
            "expected authentication endpoint allowed"
        );
    }
    for endpoint in [
        "https://identitytoolkit.googleapis.com/v1/accounts:signUp?key=public-web-key",
        "https://identitytoolkit.googleapis.com/v1/accountsXYZ?key=public-web-key",
        "https://identitytoolkit.googleapis.com/v1/accounts:signInWithPassword/extra",
        "http://identitytoolkit.googleapis.com/v1/accounts:signInWithPassword",
        "https://identitytoolkit.googleapis.com.evil.test/v1/accounts:signInWithPassword",
        "https://securetoken.googleapis.com/v1/token",
        "http://127.0.0.1:8080/v1/auth/other",
    ] {
        assert!(
            !allowed(endpoint),
            "unexpected authentication endpoint allowed"
        );
    }
}

#[test]
fn firebase_action_colon_must_not_be_an_optional_named_path_parameter() {
    let ambiguous =
        pattern("https://identitytoolkit.googleapis.com/v1/accounts:signInWithPassword?key=*");
    let endpoint = UrlPatternMatchInput::Url(
        url::Url::parse(
            "https://identitytoolkit.googleapis.com/v1/accounts:signInWithPassword?key=public-web-key",
        )
        .unwrap(),
    );
    assert!(!ambiguous.test(endpoint).unwrap());
}
