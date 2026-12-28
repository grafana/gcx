# Check Type Reference

## Contents

- [Decision Tree](#decision-tree)
- [HTTP Check](#http-check)
- [Ping Check](#ping-check)
- [DNS Check](#dns-check)
- [TCP Check](#tcp-check)
- [Traceroute Check](#traceroute-check)
- [Complex Check Types (Scripted, Browser, MultiHTTP)](#complex-check-types-scripted-browser-multihttp)

## Decision Tree

```
What is the target?
├── URL (https:// or http://)
│   ├── Need to trace routing/hops? → Traceroute
│   ├── Need a multi-step or scripted user journey (script, browser,
│   │   or chained requests)? → Complex check types (see below)
│   └── Standard availability/response? → HTTP
├── Hostname or IP address (no port)
│   └── → Ping
├── Domain name (DNS resolution check)
│   └── → DNS
└── host:port (TCP connectivity)
    └── → TCP
```

For the complex branch, see [Complex Check Types](#complex-check-types-scripted-browser-multihttp).

## Alert Sensitivity

The templates below set `alertSensitivity: none`. Non-`none` values
(`low`/`medium`/`high`) tie the check to Grafana's legacy sensitivity-based
alert rules; stacks where those are unavailable or forbidden — including the
unified-alerting Grafana Cloud stack this was verified against — reject check
creation with an opaque `403 check creation denied` (the underlying reason,
"legacy alerts usage is forbidden", only appears in the raw API response).
Set a sensitivity only when the user's stack has legacy sensitivity alert
rules configured; otherwise keep `none` and alert on the check's metrics
through regular alert rules.

## HTTP Check

Tests URL availability, response codes, response time, and optional content matching.

```yaml
apiVersion: syntheticmonitoring.ext.grafana.app/v1alpha1
kind: Check
metadata:
  name: my-api-http         # gcx rewrites this to <job>-<id> after create
spec:
  job: my-api-http
  target: https://api.example.com/health
  frequency: 60000          # 60s
  timeout: 10000            # 10s, must be < frequency
  enabled: true
  labels:
    - name: environment
      value: production
  probes:
    - Atlanta
    - Frankfurt
    - Singapore
  alertSensitivity: none       # see "Alert Sensitivity" above
  basicMetricsOnly: false
  settings:
    http:
      validStatusCodes: [200]    # empty = accept 2xx/3xx
      validHTTPVersions: ["HTTP/1.1", "HTTP/2.0"]
      method: GET
      noFollowRedirects: false
      tlsConfig:
        insecureSkipVerify: false
      headers: []                # list of "Name: value" strings, not a map
      body: ""
      failIfNotSSL: false
      failIfSSL: false
```

Key HTTP fields:
- `validStatusCodes`: acceptable HTTP status codes; empty = default (2xx/3xx)
- `headers`: request headers as a list of `"Name: value"` strings (e.g.
  `["X-Environment: staging"]`) — the API rejects a map here
- `failIfNotSSL`: fail if response is not HTTPS
- `noFollowRedirects`: `true` to test redirect behavior
- `body`: POST body; set `method: POST` for non-GET

## Ping Check

Tests ICMP reachability and round-trip time to a hostname or IP.

```yaml
apiVersion: syntheticmonitoring.ext.grafana.app/v1alpha1
kind: Check
metadata:
  name: my-server-ping
spec:
  job: my-server-ping
  target: 10.0.1.50          # hostname or IP, no port
  frequency: 60000
  timeout: 10000
  enabled: true
  labels:
    - name: environment
      value: production
  probes:
    - Atlanta
    - Frankfurt
    - Singapore
  alertSensitivity: none
  basicMetricsOnly: false
  settings:
    ping:
      packetCount: 3
      payloadSize: 0         # 0 = default (56 bytes)
      dontFragment: false
```

Key Ping fields:
- `packetCount`: ICMP packets per check run (1–20)
- `dontFragment`: `true` to test MTU path

## DNS Check

Tests DNS resolution for a domain and validates the response.

```yaml
apiVersion: syntheticmonitoring.ext.grafana.app/v1alpha1
kind: Check
metadata:
  name: my-domain-dns
spec:
  job: my-domain-dns
  target: example.com        # domain to resolve
  frequency: 120000          # 2min typical for DNS
  timeout: 10000
  enabled: true
  labels:
    - name: environment
      value: production
  probes:
    - Atlanta
    - Frankfurt
    - Tokyo
  alertSensitivity: none
  basicMetricsOnly: false
  settings:
    dns:
      recordType: A           # A, AAAA, CNAME, MX, NS, SOA, TXT
      server: ""              # empty = use probe default resolver
      port: 53
      protocol: UDP           # UDP or TCP
      validRCodes: ["NOERROR"]
      validateAnswerRRS:
        failIfMatchesRegexp: []
        failIfNotMatchesRegexp: []
```

Key DNS fields:
- `recordType`: DNS record type to query
- `server`: custom resolver; empty = probe default
- `validRCodes`: acceptable return codes; `NOERROR` = success

## TCP Check

Tests TCP connectivity to a host:port endpoint.

```yaml
apiVersion: syntheticmonitoring.ext.grafana.app/v1alpha1
kind: Check
metadata:
  name: my-db-tcp
spec:
  job: my-db-tcp
  target: db.example.com:5432   # must be host:port format
  frequency: 60000
  timeout: 10000
  enabled: true
  labels:
    - name: environment
      value: production
  probes:
    - Atlanta
    - Frankfurt
    - Singapore
  alertSensitivity: none
  basicMetricsOnly: false
  settings:
    tcp:
      tls: false
      tlsConfig:
        insecureSkipVerify: false
      queryResponse: []          # protocol-level send/expect pairs
```

Key TCP fields:
- `tls`: `true` to initiate TLS handshake after TCP connect
- `queryResponse`: send/expect pairs for protocol validation

## Traceroute Check

Traces the network path to a URL or hostname, measuring per-hop latency.

```yaml
apiVersion: syntheticmonitoring.ext.grafana.app/v1alpha1
kind: Check
metadata:
  name: my-api-traceroute
spec:
  job: my-api-traceroute
  target: https://api.example.com   # URL or hostname
  frequency: 300000                 # 5min; traceroute is slower
  timeout: 30000                    # higher timeout for traceroute
  enabled: true
  labels:
    - name: environment
      value: production
  probes:
    - Atlanta
    - Frankfurt
    - Singapore
  alertSensitivity: none
  basicMetricsOnly: false
  settings:
    traceroute:
      maxHops: 64          # maximum hops to trace
      ptrLookup: false     # true = resolve hop IPs via PTR records
      hopTimeout: 500      # ms per hop
```

## Complex Check Types (Scripted, Browser, MultiHTTP)

gcx validates and applies these types today — `scripted`, `browser`, and
`multihttp` are all accepted `settings` keys — but this skill doesn't cover
authoring them. For scripted/browser check authoring — the k6
single-VU/single-iteration execution model, `expect()` vs bare `check()`
semantics, secrets, deterministic scripts, robust browser locators — install
the `synthetic-monitoring-checks` skill:

```bash
npx skills add grafana/skills -s synthetic-monitoring-checks
```

Then pull an existing check as a starting template. For scripted/browser,
`--decode-script` gives you the plain-text script (it's a no-op for
MultiHTTP, which has no script field to decode):

```bash
gcx synthetic-monitoring checks get <ID> -o yaml --decode-script
```
