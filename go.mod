module unheaded

go 1.26.0

// Toolchain pin: the stdlib vulnerability surface is set here, not by
// setup-go's version selector or runner-image drift (CI reads this file with
// go-version-file). History: 1.25.10 (2026-05-08 govulncheck closure), 1.25.12
// (2026-07-29 sweep), 1.25.13 (2026-09-25).
//
// 1.27.1 on 2026-09-30: golang.org/x/crypto v0.56.0 (GO-2026-6354/-6355)
// requires go >= 1.26. The 2026-07-29 sweep deferred 1.26 because govulncheck
// "cannot type-check a 1.26 module"; that holds only for a govulncheck binary
// built by an older toolchain. Built by this one (CI's `go install` after
// setup-go does exactly that) it type-checks the tree. See
// docs/security/findings-remediation-2026-07-29.md.
//
// 1.27.2 on 2026-10-13: 13 reachable stdlib vulnerabilities in 1.27.1
// (net/http, http2, crypto/tls, mime/multipart, os, html/template;
// GO-2026-6600..6617), with golang.org/x/net v0.60.0 for the http2 ones.
//
// 1.27.3 on 2026-10-21: crypto/x509 distrusts the compromised emSign
// intermediates (GO-2026-6809), reachable through every TLS client here.
//
// 1.27.4 on 2026-11-15: net/http HTTP/1 server crash, a MaxBytesReader
// header race (GO-2026-6859), reachable from every HTTP server here.
// 1.27.5 on 2026-12-25: six reachable findings in net/http, its http2,
// mime/multipart and encoding/json (GO-2026-7037, -7038, -7039, -7049, -7051,
// -7052), with golang.org/x/net v0.64.0 for the two it shares.
toolchain go1.27.5

require (
	github.com/anthropics/anthropic-sdk-go v1.84.0
	github.com/cilium/ebpf v0.22.0
	github.com/cloudflare/circl v1.6.5
	github.com/google/uuid v1.6.0
	github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4
	github.com/lib/pq v1.12.3
	github.com/rs/zerolog v1.35.1
	golang.org/x/crypto v0.60.0
	golang.org/x/net v0.64.0
	golang.org/x/sys v0.50.0
	golang.org/x/text v0.44.0
	golang.org/x/time v0.16.0
	google.golang.org/grpc v1.84.0
	google.golang.org/protobuf v1.36.12
	gopkg.in/yaml.v3 v3.0.1
	modernc.org/sqlite v1.61.0
)

replace unheaded/pkg/wotan-client => ./pkg/wotan-client

require (
	github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream v1.7.8 // indirect
	github.com/aws/smithy-go v1.24.2 // indirect
	github.com/bahlo/generic-list-go v0.2.0 // indirect
	github.com/buger/jsonparser v1.1.2 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/invopop/jsonschema v0.14.0 // indirect
	github.com/mattn/go-colorable v0.1.16 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/modelcontextprotocol/go-sdk v1.4.1 // indirect
	github.com/ncruces/go-strftime v1.1.0 // indirect
	github.com/pb33f/ordered-map/v2 v2.3.1 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/standard-webhooks/standard-webhooks/libraries v0.0.1 // indirect
	github.com/tidwall/gjson v1.18.0 // indirect
	github.com/tidwall/match v1.1.1 // indirect
	github.com/tidwall/pretty v1.2.1 // indirect
	github.com/tidwall/sjson v1.2.5 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/otel v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.opentelemetry.io/otel/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/sdk v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.47.0 // indirect
	go.yaml.in/yaml/v4 v4.0.0-rc.2 // indirect
	golang.org/x/sync v0.25.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261019180522-ce908d29299b // indirect
	modernc.org/libc v1.79.0 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)
