# Changelog

## v0.1.0 - 2026-12-22

### Breaking changes

- **runner:** a Runner schedules runs and replaces the Engine (#254) (ebc2038)
- **runner:** a Store carries a schedule and a Run State its definition (#251) (6351354)
- **sdk:** every component verb carries a required version (#243) (ddb4bf2)
- **sdk:** a fork runs every branch whose condition holds (#226) (b2f587c)

### Features

- **runner:** a secret field is sealed before the runner persists it (#250) (667a715)
- **runner:** a run reports to observers and runs under an execution context (#246) (229eb6a)
- **model:** several versions of a component live side by side (#248) (ba38e50)
- **sdk:** the Workflow Execution gains waiting, core.wait and core.signal (#241) (438ed34)
- **runner:** a concurrent fork runs its branches at the same time (#228) (592d654)
- **runner:** apply a step's retry and timeout policy (#223) (16ff867)
- **sdk:** validate definitions against a Host's declared functions (#211) (a3e172b)
- **runner:** core.end, core.fail and core.stop end a run with a payload (#212) (dce7d09)
- **runner:** persist run state through a host store and resume from it (#207) (47fcf94)
- **runner:** emit the workflow execution record (#188) (b318507)
- **runner:** add the control-flow nodes (#187) (9f9e620)
- **runner:** add the runner module foundation (#156) (980a7c0)

### Other changes

- gt repo sync (#214) (62265af)
- **release:** release the Go modules with toleo (#200) (5912d9a)
- **release:** release by merging notes and build the runner against the sdk source (#182) (a65dd46)
- Require hatua.dev/go v0.2.0
