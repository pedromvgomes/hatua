# Changelog

## v0.2.0 - 2026-12-22

### Breaking changes

- **sdk:** every component verb carries a required version (#243) (ddb4bf2)
- **sdk:** a fork runs every branch whose condition holds (#226) (b2f587c)

### Features

- **model:** several versions of a component live side by side (#248) (ba38e50)
- **sdk:** the Workflow Execution gains waiting, core.wait and core.signal (#241) (438ed34)
- **runner:** apply a step's retry and timeout policy (#223) (16ff867)
- **release:** serve the Go modules through go-vanity (#221) (ad7b331)
- **sdk:** validate definitions against a Host's declared functions (#211) (a3e172b)
- **runner:** core.end, core.fail and core.stop end a run with a payload (#212) (dce7d09)
- **runner:** emit the workflow execution record (#188) (b318507)
- **sdk:** ship the core verbs' manifests with the sdk (#168) (080ab35)
- **model:** the connection rules run, and absence is silence (#49) (5166442)
- **model:** a Segment becomes a Block, and every Template is checked (#41) (12025df)
- the canvas is how a workflow is built (#40) (048fcea)
- core.try, and the binding item and the failure share (#38) (261b015)
- core.repeat and core.set_var, and a variable that declares its type (#36) (3642f01)
- Blocks, Boards, and closed namespace roots (#34) (df2f7a6)
- **apex:** hatua.dev answers the Go module path (#58) (0875047)
- the Template input, Run Context, and the type marking settled (#17) (864f7fd)
- **expressions:** what each parameter is for, and the namespace summary the generator dropped (#13) (42faf85)
- **react:** the Library tab, the manifest store, and a Host that fetches (#11) (af290a3)
- **expression:** the shared {{ … }} language, its toolchain and its corpus (#7) (dcbe4f0)
- **source:** settle the YAML contracts and scaffold both SDKs (#6) (71bc932)

### Other changes

- **deps:** bump golang.org/x/text from 0.44.0 to 0.45.0 in /source/sdk/go (#260) (c29e4f8)
- gt repo sync (#214) (62265af)
- **deps:** bump golang.org/x/text from 0.41.0 to 0.44.0 in /source/sdk/go (#201) (20454e4)
- **release:** release the Go modules with toleo (#200) (5912d9a)
