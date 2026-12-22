# Changelog

## v0.2.0 - 2026-12-22

### Breaking changes

- **sdk:** every component verb carries a required version (#243) (ddb4bf2)
- **sdk:** a fork runs every branch whose condition holds (#226) (b2f587c)

### Features

- **sdk:** the Workflow Execution gains waiting, core.wait and core.signal (#241) (438ed34)
- **runner:** apply a step's retry and timeout policy (#223) (16ff867)
- **sdk:** validate definitions against a Host's declared functions (#211) (a3e172b)
- **runner:** core.end, core.fail and core.stop end a run with a payload (#212) (dce7d09)
- **runner:** emit the workflow execution record (#188) (b318507)
- **sdk:** ship the core verbs' manifests with the sdk (#168) (080ab35)

### Other changes

- **deps-dev:** bump @types/node from 26.6.11 to 26.6.12 in /source (#264) (4d6832a)
- **deps-dev:** bump @types/node from 26.6.7 to 26.6.11 in /source (#204) (130b682)
- **deps-dev:** bump @types/node from 26.6.6 to 26.6.7 in /source (#185) (814a160)
- **release:** release by merging notes and build the runner against the sdk source (#182) (a65dd46)
- **deps-dev:** bump vitest from 3.2.7 to 5.0.1 in /source (#96) (b7b15a0)
- **deps:** bump zod from 4.6.5 to 4.6.7 in /source (#112) (7f1218a)
- **deps:** bump zod from 4.5.4 to 4.6.5 in /source (#79) (812c6c9)
- **deps:** bump yaml from 2.9.0 to 2.9.1 in /source (#81) (4fd215f)
- **release:** 0.1.1, and a publish that finishes what is missing (#68) (c9026b0)
