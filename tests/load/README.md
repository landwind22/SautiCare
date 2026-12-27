# tests/load

`budget.go` names the load that intake must carry: 200 callers in the middle of a report at the same moment, at least 50 emergencies open at once, and 95 percent of the answers within 800 ms.

`tests/e2e/load_test.go` (`TestTwoHundredCallersAtOnce`) checks it. Each caller dials the shared code from a number of their own and answers all eight screens, five to ten times faster than a person would. It plays two scenes: many emergencies across every ward, and one accident that all 200 callers report. The test uses intake-gw's own components and a real PostgreSQL. It fails if one report is lost, if one caller does not hear that help is coming, or if the answers are too slow. It runs without the race detector, which would make its times meaningless. Its times are only true on a machine that does nothing else, so CI runs it by itself, after the other integration tests (`scripts/ci/integration.sh`). Alone:

```bash
tests/load/run.sh
```

The numbers and the network are synthetic. A run on this machine or in CI says nothing about the production hardware, the mobile networks or the voice line. Those need their own run before launch.
