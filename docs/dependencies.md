# Dependencies in the program

From `go list -deps`. The tests also use the query engine of Prometheus, which needs a few more.

| Module | Licence |
|---|---|
| github.com/prometheus/prometheus, client_golang, client_model, common | Apache-2.0 |
| go.yaml.in/yaml/v3 | MIT and Apache-2.0 |
| github.com/beorn7/perks, github.com/cespare/xxhash, github.com/dennwc/varint, github.com/pandatix/go-abnf, go.uber.org/atomic | MIT |
| github.com/gogo/protobuf, github.com/grafana/regexp, github.com/munnerz/goautoneg, golang.org/x/sys, golang.org/x/text, google.golang.org/protobuf | BSD |

The files in `examples/` name the sources of their thresholds and bucket lists: etcd (Apache-2.0), Argo CD
(Apache-2.0) and Awesome Prometheus Alerts (CC BY 4.0).
