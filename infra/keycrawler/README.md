# T-054 — KeyCrawler (validation only)

`KeyCrawler` (`Magniquick/KeyCrawler`, pinned at commit `ea3c0b2`) is used as a
**validator**, never as a fetcher. The pipeline does not crawl the network for
keyboxes; community key material is both a legal and an attestation risk, and a
keybox that did not come from the owner's authorised channel will not pass
Play Integrity anyway.

## Files

| File | Purpose |
|---|---|
| `sources.json` | The only accepted source list. Ships **empty** with `live_crawl: false`. |
| `validate-sources.sh` | Fails closed unless `live_crawl` is false and every entry has `id`, `provenance`, `authorised_by`, `authorised: true` (and a matching SHA256 when it points at an archive). |
| `refresh.sh` | Installs an owner-supplied `keybox.xml` / `p256.key` into a profile **idempotently**; re-running it is a no-op when the content is unchanged. |

## Usage

```bash
# 1. sanity-check the source list (no network access)
infra/keycrawler/validate-sources.sh

# 2. preview what a provisioned keybox would change
infra/keycrawler/refresh.sh --keybox /secure/keybox.xml \
  --p256 /secure/p256.key --profile /tmp/stage --dry-run

# 3. apply it to a profile stage
infra/keycrawler/refresh.sh --keybox /secure/keybox.xml \
  --p256 /secure/p256.key --profile /tmp/stage
```

`refresh.sh` runs `validate-sources.sh` first, so a source list that enables
live crawling blocks the refresh.

## Adding an authorised source

Append to `sources.sources[]`:

```json
{
  "id": "owner-lab-2026-01",
  "provenance": "owner provisioning ticket ZD-123",
  "authorised_by": "owner",
  "authorised": true
}
```

If the entry references a file, add `"archive": {"path": "...", "sha256": "..."}`.
`validate-sources.sh` verifies that digest before anything is copied.

## Out of scope by design

- No crawling, no scraping, no community keybox download.
- No key material in git; `refresh.sh` only copies from a path the operator owns.