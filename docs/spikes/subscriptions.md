# Subscriptions vs API credits (2026-12-06)

> Desk research by a research agent. Provider terms changed often in 2025–2026: re-check the cited pages before acting. Not verified by hand, except: the owner confirmed on 2026-12-06 that a Max subscription added $100 of API credit to his Console account.

# Spike: running familiar on consumer subscriptions instead of API credits

Researched 2026-12-06. Every claim is labeled:
- **[Terms]**: legal terms.
- **[Docs]**: official vendor documentation or help center.
- **[Reported]**: news or forums.
- **[Inference]**: my reading.

Policies changed several times in 2025–2026, so the dates matter.

---

## 0. Bottom line

1. **Anthropic: a subscription OAuth token can't go in model-gate.**
   - Subscription auth is only allowed inside Anthropic's own unmodified clients: Claude Code CLI, Desktop, web, mobile and the Agent SDK. The token sits with the client.
   - A gateway may only *pass through* the client's own `Authorization` header.
   - Anthropic's docs bar third parties from "collect[ing], stor[ing], or intermediat[ing] Claude.ai credentials or session tokens". Third-party harnesses (OpenCode, Hermes, Goose) on Claude OAuth have been blocked and enforced against since January–April 2026.
   - **The new legitimate subscription route fits the proxy pattern exactly.** Since 2026-10-07, Max ($100/mo) and Ultra ($200/mo) include $100/$200 a month of **Claude API credits** in a linked Console org.
   - Those credits are an ordinary API key. The key can live in model-gate, work with any harness, and pay at API rates. It does not cover Claude Code.
2. **OpenAI: ChatGPT plan usage is now officially open to third-party harnesses.**
   - "Sign in with ChatGPT", with plan usage, launched at DevDay on 2026-09-29.
   - OpenCode and OpenClaw are reported among the open-source apps.
   - The design is per-user OAuth (PKCE, localhost callback, refresh token) held by the client app on the user's device.
   - Remotely hosted apps need OpenAI's approval through a waitlist.
   - Codex CLI is also officially documented for running on trusted private CI with ChatGPT auth (an `auth.json` refreshed in place).
   - Proxy holding the token: not a documented pattern. It's gray, see §2.
3. **GitHub Copilot.** It officially supports OpenCode as of 2026-01-16, but since 2026-06-01 it is token-metered AI Credits ($10/$39 a month buys $10/$39 of credits). That is effectively API pricing with a small allowance, not a subsidy.
4. **Google Gemini/Antigravity subscriptions in third-party tools:** prohibited, and bans are widely reported. Use a Gemini API key instead.

**For familiar** (credential-free pods, model-gate holds keys):

- **Cleanest legitimate win:** take Max or Ultra, link a Console org, and put that org's API key in model-gate. That gives $100–200 a month of API usage at zero marginal cost and keeps the architecture unchanged.
- **Bigger subsidized pool, with a different design:** the interactive Claude subscription. Running Claude Code itself in the pod with the user's own login is allowed, but it breaks the "pods hold no credentials" rule.
- **OpenAI equivalent:** ChatGPT plan usage through Codex CLI or OpenCode with the token in the pod. It's legitimate for one user on private infrastructure, but the token also sits where the agent runs.

---

## 1. Anthropic

### 1.1 What the terms and docs say

**[Terms] Consumer Terms** (effective 2025-10-08, still current; https://www.anthropic.com/legal/consumer-terms):

- "Except when you are accessing our Services via an Anthropic API Key or where we otherwise explicitly permit it", you may not "access the Services through automated or non-human means, whether through a bot, script, or otherwise."
- "You may not share your Account login information, Anthropic API key, or Account credentials with anyone else."
- The terms don't mention Claude Code. The "explicitly permit" carve-out is what the Claude Code docs supply.

**[Docs] Claude Code "Legal and compliance"** (https://code.claude.com/docs/en/legal-and-compliance, fetched 2026-12-06):

- "OAuth authentication is intended exclusively for purchasers of Claude Free, Pro, Max, Ultra, Team, and Enterprise subscription plans and is designed to support ordinary use of Claude Code and other native Anthropic applications."
- "Developers building products or services ... including those using the Agent SDK, should use API key authentication ... Anthropic does not permit third-party developers to offer Claude.ai login into their own applications, or to route requests through Free, Pro, Max, or Ultra plan credentials on behalf of their users. Moreover, developers may not collect, store, or intermediate Claude.ai credentials or session tokens — sign-in to a Claude account must complete through Anthropic's own flow."
- It does not prevent "an end user from signing in to the unmodified Claude Code binary with their own Claude subscription, including where a platform hosts Claude Code."
- "Advertised usage limits for Pro, Max, and Ultra plans assume ordinary, individual usage of Claude Code and the Agent SDK."
- "Anthropic reserves the right to take measures to enforce these restrictions and may do so without prior notice."

### 1.2 Case by case

| Use | Status | Basis |
|---|---|---|
| (a) Claude Code interactive with Pro/Max/Ultra | **Allowed** | [Docs] above; this is the core product |
| (b) `claude -p` headless, CI, server | **Allowed, within "ordinary, individual usage"** | [Docs] the auth page documents `claude setup-token` "for CI pipelines, scripts, or other environments where interactive browser login isn't available". The support article (https://support.claude.com/en/articles/15036540, latest update 2026-10-07) says Agent SDK and `claude -p` usage "still count against your subscription limits". [Reported] at least one Max account was suspended after code spawned many automated `claude -p` subprocesses (claudeissues.com #47046). Treat heavy fan-out as a risk. |
| (c) Agent SDK with subscription login | **Allowed for your own personal use** (draws on subscription limits); **not** for products offered to others | [Docs] support article 15036540. The legal doc says developers should use API keys. In February 2026 the docs briefly read as banning the SDK on OAuth outright; Anthropic called that confusing and clarified it (The Register, 2026-02-20). [Inference] Self-use by the subscriber is tolerated. Building a "product" on it is not. |
| (d) Third-party harness (OpenCode, Hermes, Goose, OpenClaw) on Claude OAuth | **Not allowed** | [Docs] "may not ... intermediate Claude.ai credentials". [Reported] timeline below. |
| (e) `claude setup-token` | **Allowed** for Claude Code / CI | [Docs] one-year OAuth token, set as `CLAUDE_CODE_OAUTH_TOKEN`. Needs Pro/Max/Ultra/Team/Enterprise. Can't start Remote Control or fetch claude.ai connectors. Ignored in `--bare` mode. |
| (f) Remote Control / web / mobile | **Allowed**, subscription only | [Docs] https://code.claude.com/docs/en/remote-control: "API keys are not supported". A setup-token "can't establish Remote Control sessions" (needs a full-scope login). Remote Control is **refused when a custom `ANTHROPIC_BASE_URL` is set**. Server mode (`claude remote-control --spawn worktree --capacity N`) runs many sessions from one process, and transcripts are stored on Anthropic servers. |

**[Reported] Enforcement timeline against third-party harnesses:**

| Date | Event | Sources |
|---|---|---|
| ~2026-01-09 | Server-side checks block third-party tools "spoofing the Claude Code harness"; OpenCode users reported bans, OpenCode issue #6930 | VentureBeat; The New Stack |
| 2026-02-18/19 | Docs updated to explicitly ban consumer OAuth in third-party tools | https://www.theregister.com/2026/02/20/anthropic_clarifies_ban_third_party_claude_access |
| 2026-04-04 | Subscription OAuth no longer covers third-party harnesses, starting with OpenClaw; usage moves to paid "extra usage" at API rates | https://techcrunch.com/2026/04/04/anthropic-says-claude-code-subscribers-will-need-to-pay-extra-for-openclaw-support/ |
| 2026-05-13 | Announced a separate monthly "Agent SDK credit" from 2026-06-15 (Pro $20, Max5x $100, Max20x $200) for `claude -p`, GitHub Actions and third-party agents | https://venturebeat.com/technology/anthropic-reinstates-openclaw-and-third-party-agent-usage-on-claude-subscriptions-with-a-catch |
| 2026-06-15 | **Paused.** "For now, nothing has changed: Claude Agent SDK, `claude -p`, and third-party app usage" draw from subscription limits | [Docs] support article 15036540; The New Stack, DevOps.com |
| 2026-10-07 | Max/Ultra/Team get monthly Claude API credits instead (§1.4) | — |

**Ambiguity to flag.** The 2026-06-15 support note says "third-party app usage" still draws on subscription limits. It seems to mean apps built on the Agent SDK where the user signs in through Anthropic's own flow. The legal page still forbids third-party developers offering Claude.ai login or intermediating tokens.

[Inference] A harness that reimplements the API with a scraped Claude Code OAuth token, which is how OpenCode's Anthropic plugin worked, is plainly out. A harness that *embeds the official Agent SDK*, with the user logging in through Anthropic's flow, is murkier. Don't build familiar on that gap.

### 1.3 Gateway / ANTHROPIC_BASE_URL

[Docs] https://code.claude.com/docs/en/llm-gateway, "Subscriptions and gateways":

- Setting only `ANTHROPIC_BASE_URL` keeps the subscription login as the credential. Requests route through the gateway with subscription limits and billing.
- "Gateways that pass this traffic on to Anthropic must forward `Authorization` and the OAuth capability in `anthropic-beta`."
- If a gateway credential (`ANTHROPIC_AUTH_TOKEN`, `apiKeyHelper`) is set, it replaces the subscription, and billing is per token to whoever owns the forwarded credential.

So:

- **Technically,** model-gate can sit in the path for audit, budget enforcement and logging. The OAuth bearer still originates in the pod and passes through.
- **Proxy injecting the subscription token:** a pod with no credential, model-gate adds `Authorization: Bearer <setup-token>`. This might well work mechanically, since Claude Code just sends whatever bearer it has. But it is exactly "collect, store, or intermediate Claude.ai ... session tokens".
  - [Inference] For a single subscriber on his own infrastructure using the unmodified Claude Code binary, the purpose of that clause (no reselling, no token brokering) isn't violated in spirit. Its letter covers it, though, and it would also break Remote Control, which refuses a custom base URL.
  - **Treat it as not sanctioned**, and ask Anthropic sales/support if it matters.
- **Account risk** if enforcement flags it: suspension. Anthropic reserves the right to enforce "without prior notice", and reports of instant bans in January 2026 involved token reuse outside Claude Code.

### 1.4 The route that fits model-gate: monthly API credits (since 2026-10-07)

[Docs] https://platform.claude.com/docs/en/about-claude/api-credits-for-subscribers and https://claude.com/changelog/monthly-api-credits-max-team:

- **Amounts:** Max $100 a month, Ultra $200 a month, Team up to $500 pooled. Pro, Free and Enterprise are not eligible.
- **Covers:** Claude API, Managed Agents, the Agent SDK with an API key, and the playground.
- **Does not cover:** Claude Code (even a Console-key session in that org) or extra usage.
- **Rules:** You link one Console org. Credits don't roll over and expire each billing cycle. When they run out, requests stop, unless you've bought credits or turned on auto-reload. Credits are never charged to the plan.
- **Rate-limit tier:** linking the org lifts it to at least the Start tier.

**Fit for familiar:**

- A normal Console API key goes in model-gate. Pods stay credential-free, any harness works, and it's fully within the terms.
- Use a dedicated workspace with a spend limit, which the docs suggest.
- [Inference] With no purchased balance, the credits work as a hard monthly cap — a natural budget backstop.

### 1.5 Limits

[Docs] https://support.claude.com/en/articles/11049741 (dated 2026-10-30):

- Current individual plans: Pro, Max ($100, 5x Pro) and Ultra ($200; the former Max 20x tier, renamed 2026-10-30).
- There is a 5-hour session window plus a weekly cap across all models, and a separate weekly cap for Fable models.
- Anthropic "may add weekly or monthly caps ... at its discretion" and doesn't "guarantee uninterrupted service".
- Claude Code, the web app, desktop and mobile share one pool.

[Reported] Ultra reportedly has no 5-hour limit for verified accounts, and its weekly multiple is reported as 10x or 20x. These figures are unconfirmed.

**Always-on implication** [Inference]:

- A watch officer every 15 minutes (96 runs a day) on `claude -p` burns weekly quota continuously and is the pattern Anthropic calls out as not "ordinary, individual usage".
- Use small models or API credits for that loop. Keep subscription quota for interactive and builder sessions.

### 1.6 Token lifetime

- **`setup-token`:** 1 year, not refreshed.
- **`/login` credentials:** refreshed automatically, with an end date shown by `claude auth status --text`. Using Claude Code does not extend the login. Remote Control sessions disconnect when it lapses.
- Credentials are stored in `~/.claude/.credentials.json` (mode 0600) on Linux.

---

## 2. OpenAI

### 2.1 Codex CLI with ChatGPT auth

[Docs] https://learn.chatgpt.com/docs/auth (formerly developers.openai.com/codex/auth):

- **Two auth modes:** ChatGPT sign-in, which uses plan allowance, and API key, which is billed at standard API pricing.
- **Headless:** device code login, `codex login --device-auth`, beta. For personal accounts, first enable it in ChatGPT security settings.
- **Storage and refresh:** tokens are cached in `~/.codex/auth.json` or the OS keyring and refreshed automatically. "Treat ~/.codex/auth.json like a password."
- **Automation:** "API keys are still the recommended default for automation."

**[Docs] ChatGPT auth on CI is officially documented:** https://learn.chatgpt.com/docs/auth/ci-cd-auth.md, "Maintain Codex account auth in CI/CD (advanced)".

- Seed `auth.json` with `codex login` on a trusted machine, store it as a secret or on a persistent runner, and run `codex exec --json`.
- Codex refreshes when `last_refresh` is older than about 8 days, and on a 401. You write back the refreshed file.
- Conditions: trusted private infrastructure only, "not ... public or open-source repositories".
- "Use one `auth.json` per runner or per serialized workflow stream. Do not share the same file across concurrent jobs or multiple machines."
- It does "not guarantee the same session lasts forever."

So `codex exec` on a home cluster with the owner's ChatGPT plan is a documented, sanctioned pattern. One copy of the token per serialized stream.

Enterprise-only "Codex access tokens" are "intended for trusted scripts, schedulers, and private CI runners". They are not available on Plus/Pro.

**Custom base URL / proxy:** [Docs] a custom model provider with `requires_openai_auth = true` lets you "sign in with ChatGPT or an API key ... useful when you access OpenAI models through an LLM proxy server".

[Inference] That is a pass-through where the client holds the ChatGPT token and the proxy forwards it. It is not documented as the proxy holding the token.

The Codex SDK and `codex app-server` wrap the same CLI and auth (same `auth.json`). I found no separate terms for them.

### 2.2 Third-party harnesses: "Sign in with ChatGPT" plan usage

[Reported] DevDay, 2026-09-29: https://thenewstack.io/sign-in-with-chatgpt/ and https://www.developersdigest.tech/blog/sign-in-with-chatgpt-coding-agents-plan-usage-2026 (2026-10-07).

- Plus and Pro users can let participating apps draw from the same Work+Codex allowance.
- Per-app weekly caps are set in ChatGPT settings. When a cap is hit, usage stops; it never falls back to paid billing.
- Reported apps include Amp, Warp, Kilo Code and Devin, plus open-source OpenCode, OpenClaw and Pi (eesel.ai).
- [Reported] OpenCode desktop shows a native "Sign in with ChatGPT" option (dev.classmethod.jp, 2026-11-24).

[Docs]:

- https://developers.openai.com/cookbook/articles/sign-in-with-chatgpt: "ChatGPT plan usage is available to open-source projects, personal projects that run locally, and selected private apps." "If you're building a paid or remotely hosted app, join the waitlist."
- https://developers.openai.com/siwc/token-sharing-open-source: plan usage is "an optional capability" for "open-source and locally hosted apps".

Technical details [Reported, from the Developers Digest summary of the docs]:

- OAuth with PKCE, a localhost (127.0.0.1) callback, and `offline_access` for a refresh token.
- The Responses API only.
- The `temperature`, `top_p` and `max_tokens` parameters are dropped.
- Docker's docs say the credential is per user and should not be shared or put in CI.

Is OpenAI's cutover to this official route enforced against the older plugins that reused the Codex client ID (numman-ali/opencode-openai-codex-auth etc.)? I found no ban reports for OpenAI comparable to Anthropic's or Google's. [Inference] Use the official SIWC route, not the legacy plugins.

**For familiar** [Inference]:

- OpenCode in a pod on a home cluster, used only by the subscriber, is close to "personal project that runs locally / self-hosted". Not obviously "remotely hosted" in the sense meant, which is a hosted service for other users.
- The OAuth token and refresh token would live in the pod, though. Moving them into model-gate, so the proxy injects the bearer for OpenCode, is not documented anywhere. It's technically plausible, since the token is just an `Authorization` header to the Responses backend, but undocumented, with refresh-token rotation problems.
- The Codex CI guide's "one copy per serialized stream" rule suggests a single holder (model-gate) is *more* consistent with the token-refresh model than copies in many pods.

### 2.3 Plans and limits

[Docs]:

- **Plans** (https://help.openai.com/en/articles/9793128): Plus $20; Pro 100, Pro 200 and Pro 500 at $100, $200 and $500 a month. A reduction to Pro 200 announced 2026-09-29 was cancelled, and Pro 100/500 allowances doubled. The page gives no multiplier against Plus.
- **Codex allowance** (https://help.openai.com/en/articles/11369540): 5-hour and weekly windows. Codex, ChatGPT Work, Excel and Workspace Agents share one pool. Plus/Pro can buy credits. No published message or task counts. GPT-5.4 was removed from ChatGPT-auth Codex on 2026-08-31. The page says nothing on automated use.

---

## 3. Other routes

- **GitHub Copilot → OpenCode: allowed.** [Docs] https://github.blog/changelog/2026-01-16-github-copilot-now-supports-opencode/ says Pro, Pro+, Business and Enterprise can sign into OpenCode through device login.
  - Since 2026-06-01 billing is usage-based: AI Credits drawn down "according to the published API rates". Pro $10 includes $10 of credits and Pro+ $39 includes $39 (https://github.blog/changelog/2026/04/27/github-copilot-is-moving-to-usage-based-billing/).
  - [Reported] New individual sign-ups were paused as of 2026-06-02.
  - [Inference] That means no subsidy beyond the plan price, so it's only interesting as a cheap way to reach several model vendors. The GitHub token sits in the client.
- **Google AI Pro/Ultra (Gemini CLI / Antigravity) in third-party tools: not allowed.** [Reported] Since February 2026 there have been many 403 "violation of Terms of Service" bans for OpenCode and OpenClaw OAuth users on Google's own forum, for example https://discuss.ai.google.dev/t/paid-pro-subscriber-banned-instantly-for-testing-opencode-oauth/124403. Only first-party clients are allowed; use a Gemini API key otherwise.

---

## 4. Where the credential lives

| Route | Legit? | Credential must sit with agent? | Proxy can hold it? | Lifetime / refresh | Misuse risk |
|---|---|---|---|---|---|
| Claude Code (interactive, `-p`, Remote Control) on Pro/Max/Ultra | Yes | Yes, with the unmodified Claude Code binary | Pass-through only (forward `Authorization` + `anthropic-beta`); injection not sanctioned; Remote Control refuses a custom base URL | `/login` refreshes, with an end date; `setup-token` lasts 1 year | Suspension, "without prior notice", for heavy automation or token reuse |
| Agent SDK on subscription login (self-use) | Yes for self-use; not for products | Yes | Same as above | Same | Same |
| Third-party harness on Claude OAuth | **No** | — | — | — | Blocked or banned (January–April 2026) |
| Max/Ultra API credits ($100/$200 a month) via Console key | **Yes** | **No** | **Yes**: an ordinary API key in model-gate | Static key; credits monthly, no rollover | None beyond normal API terms |
| Codex CLI / `codex exec` / app-server on ChatGPT plan | Yes, on trusted private infrastructure | Yes (`auth.json`) | Pass-through via `requires_openai_auth`; holding the token in a proxy is undocumented | Auto-refresh; reseed if refresh fails | Low reported; one copy per stream |
| OpenCode etc. via Sign in with ChatGPT plan usage | Yes for open-source/local; hosted apps need approval | Yes (the app holds the OAuth refresh token) | Undocumented | Refresh token (`offline_access`) | Per-app weekly cap; no ban reports found |
| Copilot → OpenCode | Yes | Yes | Undocumented | Device login | Low; but metered |
| Gemini subscription → third party | **No** | — | — | — | Bans reported |

---

## 5. Economics (rough)

**API list prices, per million tokens, input/output:**

- [Docs, Claude API skill table cached 2026-11-03]: Opus 5.5 $4/$20, Sonnet 5.5 $2/$10, Haiku 5.5 $0.10/$0.50, Fable 5.2 $8/$40. Cache reads $0.10–0.20.
- [Reported, aggregators ~2026-11-30]: GPT-6.2 Sol about $2/$10, GPT-6.2 Astra about $8/$40.

**Subscriptions:**

- **Anthropic:** Pro about $20. Max $100, 5x Pro, plus $100 of API credit. Ultra $200, plus $200 of API credit.
- **OpenAI:** Plus $20; Pro $100, $200 or $500.

Neither vendor publishes token-equivalent caps. [Reported] Community estimates have long put the Claude Max 20x / Ultra interactive allowance at many times its price in API-equivalent tokens; this was the stated reason for the April 2026 crackdown ("subscriptions weren't built for the usage patterns" of third-party agents, Boris Cherny, TechCrunch 2026-04-04). Treat any multiple as unverified.

**What $100 of API credit buys** [Inference, arithmetic]:

- On Sonnet 5.5, with an agent-style mix of about 90% input (much of it cache reads) and 10% output, roughly 30–60 M tokens a month.
- On Opus 5.5, about half that.
- A 15-minute watch officer at about 20k tokens a run is 96 × 30 ≈ 2,900 runs a month, or about 58 M tokens. That's affordable only on Haiku 5.5 (about $6–10) or with heavy caching. On Sonnet it's roughly $60–150.

**Rough decision math for one person** [Inference]:

- If familiar's API spend is ≲ $100 a month, Max at $100 pays for itself through the credits alone, plus interactive Claude Code quota as a bonus. Same at ≲ $200 a month with Ultra.
- If the builder wants Opus-heavy long runs beyond that, run that piece as Claude Code with the owner's subscription login inside the builder pod. This is the only legitimate way to tap the larger subsidized pool, and it's an explicit exception to the no-credentials rule that needs a design decision.
- Or use Codex/OpenCode on a ChatGPT Pro plan, under the same exception.

---

## 6. Sources

Fetched or searched 2026-12-06.

**Anthropic, docs and terms:**

- https://code.claude.com/docs/en/legal-and-compliance
- https://code.claude.com/docs/en/authentication
- https://code.claude.com/docs/en/llm-gateway
- https://code.claude.com/docs/en/remote-control
- https://www.anthropic.com/legal/consumer-terms (effective 2025-10-08)
- https://support.claude.com/en/articles/15036540 (updates 2026-06-15, 2026-10-07)
- https://support.claude.com/en/articles/11049741 (2026-10-30)
- https://platform.claude.com/docs/en/about-claude/api-credits-for-subscribers
- https://claude.com/changelog/monthly-api-credits-max-team (2026-10-07)

**Anthropic, news:**

- https://www.theregister.com/2026/02/20/anthropic_clarifies_ban_third_party_claude_access
- https://techcrunch.com/2026/04/04/anthropic-says-claude-code-subscribers-will-need-to-pay-extra-for-openclaw-support/
- https://venturebeat.com/technology/anthropic-reinstates-openclaw-and-third-party-agent-usage-on-claude-subscriptions-with-a-catch (2026-05-13)
- https://thenewstack.io/anthropic-pauses-claude-agent-sdk-subscription-change/ (2026-06-16)
- https://devops.com/anthropic-hits-pause-on-claude-agent-sdk-billing-change-for-now/
- https://claudeissues.com/issue/47046-bug-claude-code-generated-automated-claude-bridge-subprocess-that-caused-account (user report)

**OpenAI, docs:**

- https://learn.chatgpt.com/docs/auth
- https://learn.chatgpt.com/docs/auth/ci-cd-auth.md
- https://developers.openai.com/cookbook/articles/sign-in-with-chatgpt
- https://developers.openai.com/siwc/token-sharing-open-source
- https://help.openai.com/en/articles/11369540
- https://help.openai.com/en/articles/9793128

**OpenAI, news and blogs:**

- https://thenewstack.io/sign-in-with-chatgpt/
- https://www.developersdigest.tech/blog/sign-in-with-chatgpt-coding-agents-plan-usage-2026 (2026-10-07)
- https://www.eesel.ai/blog/sign-in-with-chatgpt
- https://dev.classmethod.jp/articles/opencode-desktop-sign-in-with-chatgpt/ (2026-11-24)

**GitHub:**

- https://github.blog/changelog/2026-01-16-github-copilot-now-supports-opencode/
- https://github.blog/changelog/2026/04/27/github-copilot-is-moving-to-usage-based-billing/

**Google:**

- https://discuss.ai.google.dev/t/paid-pro-subscriber-banned-instantly-for-testing-opencode-oauth/124403
- https://flaviocopes.com/google-ai-account-bans/

**Pricing:**

- Claude API prices from the bundled claude-api skill (cached 2026-11-03)
- GPT-6.2 prices from https://vucense.com/models/gpt-6-2-sol/ and https://pricepertoken.com/pricing-page/model/openai-gpt-6.2-sol (aggregators, unverified against openai.com)
