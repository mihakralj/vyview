# AI Diagnostics

> **Question:** "What does the available router evidence suggest, and what should I check next?"
>
> **Route:** `/ai-diagnostics`
>
> **Reached from:** settings › Tools, the command palette, and more on mobile. The rail keeps `settings` highlighted while this page is open.
>
> **Status:** Implemented in the prototype. Local mock-provider tests cover request handling and browser workflows; paid-provider compatibility and target-router resource budgets require separate validation.

## Layout & Key Views

- **Connection at the top:** transient password-style API key field, provider/endpoint selector, and model selector. **Check endpoint** authenticates a model-list request before enabling the model selector. No completion or router context is sent by this check.
- **Provider detection:** recognize distinctive Anthropic, OpenRouter, OpenAI project/service-account, Gemini and Groq key prefixes. Generic `sk-` and other ambiguous keys require explicit selection; never try a key against multiple providers.
- **Providers:** OpenAI, Anthropic, Google Gemini, OpenRouter, Groq, DeepSeek and Mistral, plus custom OpenAI-compatible endpoints. Completion requests use Mozilla's `any-llm-go`; Gemini uses its documented OpenAI-compatible API. Anthropic model discovery uses its native model catalogue.
- **Custom endpoints:** enter an HTTP(S) API base URL, including its version path. For example, an Ollama server can use `http://localhost:11434/v1`. The destination is reached from the router; `localhost` means the router, not the browser. Local/private destinations are explicitly supported. Keyless custom servers are allowed. Redirects, embedded URL credentials, query strings and fragments are rejected; normal system TLS certificate verification remains enabled.
- **Models:** populate only from a successful endpoint response; no static fallback models or automatic provider switching. Discovery does not guarantee every listed model supports text completion or is authorized for the current account. Changing the key, provider or endpoint invalidates the selection.
- **Review:** Security review, Optimization review and Health review buttons populate an editable prompt. The operator can replace it with any custom prompt. No prompt runs automatically.
- **Context:** included with every review. **Preview context before sending** is unchecked by default. When checked, show the exact snapshot and a **Refresh context** action before submission. A signed context token binds submission to the displayed snapshot and expires after 10 minutes; expired or modified context is rejected.
- **Response:** plain text, identified by provider and requested model, with an advisory-only notice. Render provider text as text, never executable HTML. State output truncation explicitly. There are no tools, shell commands, configuration writes or apply buttons.

## Data Sources & Cadence

Build an allowlisted snapshot on demand, not from rendered pages or an unfiltered configuration dump:

- Latest collector timestamp, available CPU, uptime, load, memory, temperatures and measured thresholds, fan RPM, power watts, and conntrack capacity.
- Numbered anonymous interfaces: administrative/link state, MTU, measured speed, current bit rates, and cumulative error/drop counters where present. These numbers are not OS interface names.
- Configured firewall zone count and IPv4/IPv6 base-hook default actions/rule counts. These summarize configuration, not active enforcement.
- Observed ASK2 flow capacity, DPAA port count, WireGuard fast-path counters and CAAM driver count only when supplied by actual sources.

Omit missing measurements and preserve measured zeros. Do not send interface names, device/host/user names, IP or MAC addresses, descriptions, keys, raw configuration, logs or commit history. The demo supplies explicitly simulated evidence. This limited snapshot cannot establish comprehensive security or diagnose historical trends.

## UX & Security Constraints

- API keys, prompts, context and responses are not stored in URLs, browser storage, router configuration or server logs. The key exists in the page and in the active backend request; page navigation clears transient sensitive state. Do not read provider credentials or destinations from the router's environment.
- Prompts are sent as entered. Warn operators not to paste secrets or identifying information, name the destination, disclose provider charges, and require an explicit **Send review** action.
- Preserve the existing same-origin CSP. Browser requests go only to vyview; the backend contacts the chosen endpoint. Use HTTPS or an SSH tunnel for the dashboard. HTTP custom endpoints transmit credentials and context without encryption.
- `POST /api/ai/models` and `POST /api/ai/review` are narrowly scoped read-only analysis exceptions, not mutation routes. They inherit dashboard authentication, require same-origin JSON requests with a custom header, and require the session CSRF token for cookie-authenticated users. See [Security & MCP](../../architecture/security-and-mcp.md#ai-diagnostics-disclosure-boundary).
- Bound concurrency to two outbound requests, request bodies to 64 KiB, context to 32 KiB, prompts to 8,000 UTF-8 bytes, model catalogues to 2,000 entries/20 pages, upstream response reads to 2 MiB, and returned review text to 64 KiB. Model discovery times out after 20 seconds; reviews after 120 seconds, with a 4,096-token output budget.
- Disable duplicate submissions; never automatically resend a potentially billable completion. **Cancel request** cancels the HTTP operation, but cannot guarantee the provider stops billing work already started.
- Keep unavailable, authentication, catalogue, request and transport errors explicit. Never echo upstream errors that could contain credentials. Do not refresh this page through SSE; that would disrupt key, model, prompt and preview state.
