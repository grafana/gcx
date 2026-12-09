# Supplemental environment variables

The release renderer adds these entries to the reference generated from configuration metadata. Add a row here only for a supported variable missing from that metadata. See the [agent detection source](../../internal/agent/agent.go) for signal precedence.

| Variable | Scope or provider | Effect or configuration key |
| --- | --- | --- |
| `GRAFANA_CLOUD_STACK` | context | Selected stack's Grafana Cloud slug |
| `GCX_CONFIG` | global | Config file path override |
| `NO_COLOR` | global | Disable color output ([no-color.org](https://no-color.org/)) |
| `GRAFANA_PROVIDER_SLO_TOKEN` | slo | token |
| `GRAFANA_PROVIDER_SLO_ORG_ID` | slo | org-id |
| `GRAFANA_PROVIDER_SM_TOKEN` | sm | token |
| `GRAFANA_PROVIDER_SM_URL` | sm | url |
| `GCX_AGENT_SPILL_BYTES` | Output tuning | Spill threshold in bytes for the `agents` codec (default `102400` = 100 KiB). `0` disables spilling. Invalid values use the default. |
| `CLAUDECODE` | Claude Code | Boolean identity signal |
| `CLAUDE_CODE` | Claude Code | Boolean identity signal |
| `CURSOR_AGENT` | Cursor | Boolean identity signal |
| `GITHUB_COPILOT` | GitHub Copilot | Boolean identity signal |
| `COPILOT_CLI` | GitHub Copilot | Boolean identity signal |
| `COPILOT_AGENT_SESSION_ID` | GitHub Copilot CLI | Non-empty session marker |
| `AMAZON_Q` | Amazon Q | Boolean identity signal |
| `KILO` | Kilo Code | Boolean identity signal; takes precedence over `OPENCODE` |
| `QWEN_CODE` | Qwen Code | Boolean identity signal; takes precedence over `GEMINI_CLI` |
| `GEMINI_CLI` | Gemini CLI | Boolean identity signal |
| `CODEX_SHELL` | Codex | Boolean identity signal |
| `CODEX_THREAD_ID` | Codex | Non-empty session marker |
| `CODEX_SESSION_ID` | Codex | Non-empty session marker |
| `CLINE_ACTIVE` | Cline | Boolean identity signal in VS Code agent terminals |
| `GOOSE_TERMINAL` | Goose | Boolean identity signal on supported shell paths |
| `OPENCODE` | OpenCode | Boolean identity signal |
| `PI_CODING_AGENT` | Pi | Boolean identity signal |
| `HERMES_AGENT` | Hermes Agent | Boolean identity signal |
| `OPENCLAW_SHELL` | OpenClaw | The value `exec` enables agent mode. Other values, such as `tui-local` for user commands, are ignored. |
