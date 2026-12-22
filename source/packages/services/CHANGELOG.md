# Changelog

## v0.2.0 - 2026-12-22

### Breaking changes

- **sdk:** every component verb carries a required version (#243) (ddb4bf2)
- **sdk:** a fork runs every branch whose condition holds (#226) (b2f587c)

### Features

- **sdk:** the Workflow Execution gains waiting, core.wait and core.signal (#241) (438ed34)
- **runner:** apply a step's retry and timeout policy (#223) (16ff867)
- **sdk:** validate definitions against a Host's declared functions (#211) (a3e172b)
- **sdk:** ship the core verbs' manifests with the sdk (#168) (080ab35)

### Other changes

- **release:** release by merging notes and build the runner against the sdk source (#182) (a65dd46)
- **log:** log through @vipengele/ts-core-observability and drop @hatua/log (#127) (7baf066)
- **release:** 0.1.1, and a publish that finishes what is missing (#68) (c9026b0)
- Require @hatua/document v0.2.0
- Require @hatua/expressions v0.2.0
- Require @hatua/layout v0.2.0
- Require @hatua/model v0.2.0
- Require @hatua/schema v0.2.0
