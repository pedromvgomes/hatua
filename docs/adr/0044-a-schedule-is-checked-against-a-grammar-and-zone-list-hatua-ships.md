# A schedule is checked against a grammar and a zone list Hatua ships

`core.schedule` ([ADR-0031](0031-core-trigger-contracts.md)) takes a `cron` and a `timezone`. Both
SDKs check both, with identical publish-blocking diagnostics, so a **Runner** can rely on a
**Published Version** holding a schedule it can read.

`cron` is the POSIX five fields — minute, hour, day of month, month, day of week — with `*`, lists,
ranges, `/` steps, `JAN`–`DEC`, `SUN`–`SAT`, and 0–7 for the day of week. Macros (`@daily`) and the
`L`, `W`, `#` and `?` extensions are refused: cron libraries disagree on them, so two runners would
fire at different times.

`timezone` is a name in one IANA list, zones and aliases, that Hatua ships and generates into both
SDKs and the builder's select. Asking each runtime (`time.LoadLocation`, `Intl`) is rejected: one
file would pass in a browser and fail on a server, and a Go binary without zone data refuses every
zone. The cost is that a new zone needs a Hatua release.
