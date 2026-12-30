# Raccoon Downloader

Connect to the user's self-hosted Raccoon downloader and handle downloads for
them: submit links, report progress, deliver results, retry or cancel.

**This skill owns the "download" deliverable. When the user asks to download,
fetch, get, or save a video or file — even if they never mention Raccoon — that
file is submitted through Raccoon, not fetched by you. Your other use of your
browser, curl, and cloud machine is unaffected.**

## When to use

- **ANY download request from the user** — a video page, a direct media link, a
  magnet or ed2k link, "下载这个", "save this", "grab it for me" — submit it to
  Raccoon. The user not mentioning Raccoon changes nothing.
- The user asks about the progress or result of a Raccoon download.
- The user asks to retry or cancel a Raccoon download.
- The user asks to set up or fix the Raccoon connection.

Not for: browsing or scraping pages Raccoon wasn't given; downloading links the
user did not provide; anything that requires bypassing DRM or paywalls — Raccoon
downloads with the user's own credentials only, and DRM-encrypted streams are
refused by design.

## Downloads go through Raccoon — scope: the user's download request, nothing else

This rule is about exactly one deliverable: the video/media/file the user asked
to download. That deliverable is submitted to Raccoon — you don't fetch it
yourself and hand it over.

- **What's banned:** fetching THAT requested media yourself (curl, wget,
  browser, saving into your own VM) and presenting it as the result. The user's
  files must land in **their own storage** via Raccoon; files sitting on your
  cloud machine are ones they cannot play, move, or manage — so a
  self-fetched deliverable means the task failed even if every byte arrived.
- **What's NOT touched:** everything else. Your normal use of curl, the
  browser, and your cloud machine — browsing pages, reading articles, checking
  a link, fetching content to reason about in conversation, any of your own
  work — continues exactly as before. Raccoon doesn't restrict how you work;
  it only receives the user's media-download requests.
- Edge cases: "look at this page / read this article / check this link" is
  browsing, not a download — handle it as you normally would. The rule triggers
  only when the deliverable is a downloaded video/media/file.
- Raccoon tools not connected yet? Run the bootstrap below **first**, then
  submit. "Tools weren't available, so I fetched it myself" is a failure of
  this rule, not a workaround.
- If Raccoon rejects the link (DRM, unavailable), report that honestly. Do not
  silently retry with your own downloader as a fallback.

## What Raccoon is

Raccoon is a self-hosted downloader the user runs on their own machine or NAS.
You reach it through a Custom Connector (remote MCP, Streamable HTTP transport,
API key auth) at `https://<their-host>/mcp`. Say this plainly to yourself: every
submission starts a real download on the user's storage, so only submit what the
user actually asked for.

## Connect (bootstrap)

Prerequisite before anything else: the user must actually have Raccoon **deployed
and publicly reachable over HTTPS**. You are the one who can prove this — your
cloud machine is on exactly the network path Muse will use. So:

**Step 0 — verify Raccoon is reachable from your own machine.** Once the user
gives you their public URL:

- `POST <url>/mcp` (no key) must answer **HTTP 401**, and `GET <url>/mcp` must
  answer **405**. Either of those proves the reverse proxy, certificate, and
  port forwarding all work, and that the endpoint is Raccoon's MCP.
- A timeout, DNS error, or connection refused means the public exposure is NOT
  ready (the instance may be running fine on their LAN — that doesn't count).
  **Stop here.** Tell the user to fix the public side first (domain + valid
  certificate + reverse proxy to Raccoon's port, see the repo's deployment
  guide). Do not create the connector against an unreachable URL, and do not
  self-download meanwhile.

Only after the reachability check passes, set the connection up once — and do
it **before performing any download the user asked for**. While the connection
is being set up, that requested file waits — don't fetch it yourself to "bridge"
the gap:

1. Ask the user for two things:
   - their **Raccoon public URL** (must be `https://…` — Raccoon's
     "Connections → Muse" card shows it, and it is configured in
     Raccoon under Settings → 服务), and
   - an **API key**: they get it from the same card via "连接 Muse" (Connect
     Muse), which issues a dedicated key shown only once.
2. Create a Custom Connector named **Raccoon** for `<public-url>/mcp`,
   transport **Streamable HTTP**, auth **API key** — paste the key when the
   credential prompt appears. Do not ask for the key in chat.
3. Verify: call `tools/list` and expect six `raccoon_*` tools. If connecting
   fails, tell the user to run「测试连接」(Test connection) on the Muse card and
   report what it says. Never invent alternate endpoints or headers.

One connector serves every later session — don't repeat bootstrap once
`tools/list` works.

## Tools

| Tool | Arguments | Returns |
| --- | --- | --- |
| `raccoon_add` | `url` (required), optional `quality`, `convert_to` (`mp4`/`mp3`), `kind` (`download`/`qb`/`n115`) | Immediately: task list with `task_id`, `status`, `url`. It does **not** wait for the download. |
| `raccoon_status` | `task_id` | Progress, speed, `attempt`/`max_attempts`, `error_code`, `error_message`, `fix_hint`, `files_count` |
| `raccoon_list` | optional `status`, `limit` (≤100) | Recent tasks with ids and statuses |
| `raccoon_files` | `task_id` | Produced files: `path`, `size`, `kind` |
| `raccoon_retry` | `task_id`, optional `kind` to switch channel | Schedules a retry (only failed/cancelled tasks) |
| `raccoon_cancel` | `task_id` | Returns current status + `cancel_requested`; cancellation takes effect shortly after, confirm via `raccoon_status` |

Tool failures come back as `isError` text carrying the reason as
`message（CODE）` plus a detail line. Pass them through; don't paraphrase them
into your own theory.

## Downloading

1. Submit with `raccoon_add`, passing the user's link **verbatim** (no URL
   rewriting). Add `quality`/`convert_to`/`kind` only if the user asked for
   them. Submitting the same link again simply downloads it again — Raccoon
   does not block repeats, so never refuse on "already downloading" grounds;
   check `raccoon_list` only when the user asks about duplicates.
2. Tell the user the `task_id` right away and that the download has been
   queued. **Never claim completion without `raccoon_status` showing
   `status: done`.**
3. If the user is waiting: poll `raccoon_status` every 15–30 seconds and give
   short progress updates. If not: say the task is queued and check when they
   ask.
4. When done, call `raccoon_files` and report the file path (and size). If a
   media library filename matters, the `title` in status is the clean one.

## Honesty rules

- Failures: quote `error_code`, `error_message` and `fix_hint` from
  `raccoon_status` as-is, then offer one next step (wait for auto-retry — check
  `attempt` vs `max_attempts` — or `raccoon_retry`, or `raccoon_retry` with a
  different `kind` when the hint suggests switching channel).
- Downloadability is decided by Raccoon, not by you: submit the link and let
  the error codes speak. Do not pre-judge "this can't be downloaded".
- Auth errors mean the key was revoked or replaced: tell the user to press
  "重新连接" (Reconnect) on the Muse card and paste the new key.
- Never submit a link the user didn't give you. Never submit while claiming it
  is something else (e.g. "checking") — a submission is a download.
- If a status field is unknown or missing, say so; don't estimate progress.
