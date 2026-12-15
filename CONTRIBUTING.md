# Contributing

Thank you for helping improve resource-pricing.

## Contributor License Agreement

A signed Contributor License Agreement (CLA) is required before a pull request can merge. See [CLA.md](CLA.md).

Signing happens once, on GitHub:

1. Open your pull request.
2. The CLA Assistant bot comments on it with a link to the agreement.
3. Follow the link and sign with your GitHub account.
4. The bot's status check on your pull request turns green. Later pull requests need no new signature.

## Development

Requirements: Go (the version in `go.mod`) and Node.js 22 or later. Every tool is pinned and run through `go tool`; nothing else needs installing.

```sh
go tool mage -l          # list targets
go tool mage all         # everything CI runs
go tool mage test        # Go tests (no network)
go tool mage proto:generate
```

Rules that keep the dataset trustworthy:

- `proto/dc3/pricing/v1` is the only definition of the data contract. Regenerate `pkg/model` and `schema/` with `go tool mage proto:generate`; never edit them by hand.
- `/v1` changes are additive only; `buf breaking` runs in CI.
- Data files must be deterministic: no timestamps, records sorted by id, amounts as decimal strings.
- Collector tests use recorded fixtures in `testdata/`; CI never touches the network.
- Files under `manual/` change only through reviewed pull requests and must cite `source_url` and `as_of`.

See "Adding a collector" in the [README](README.md).
