# Misfit Bot agent guide

This file supplements `AGENTS.md`. It records the message and embed conventions
for anyone working in this repository.

## Bot messages and embeds

- Use embeds for core and builtin slash-command responses and archive/DM messages.
  Send them with `ctx.Respond` using `embed.Info`, `embed.Success`, `embed.Warning`,
  or `embed.Error`. Use `embed.New()` for structured fields or a custom layout.
  Do not introduce new plain-text `ReplyText` responses for these surfaces.
- Keep attachments in `Files` or `RespondWithFiles`. Use an embed for the message
  body and an embed fallback when an upload fails.
- Choose the helper by outcome: `Info` for neutral status, `Success` for completed
  actions, `Warning` for usage problems or partial success, and `Error` for failed
  actions or denied permissions.
- Only red error embeds auto-delete after 7 seconds. Success, info, warning, and
  plain-text responses stay visible. Do not change that behavior accidentally.
- The current `/voice` command still uses plain text. Migrate it when that command
  is changed; its old format is not the standard for new work.

## Copy and layout

- Titles are short action labels. No decorative emojis in titles. Established
  feature markers such as the cleanup broom or ticket icon may remain.
- No em dashes in new user-facing prose. Use a colon, semicolon, period, or `·`
  for metadata separation where the existing layout uses it.
- The `valueOrDash` placeholder in `/info` is a legacy field-layout exception,
  not prose punctuation to copy into new messages.
- Keep descriptions direct and concise. State what happened, the key entity or
  count, and the next step when one is needed. No marketing or AI-like filler.
- Errors must describe the observable missing state or failure and give recovery.
  Do not blame the caller or invent a cause. If a lookup failed, name the explicit
  argument or retry that bypasses it.
- Use Markdown for commands and IDs, and bold only the key entity. Prefer
  structured fields for metadata-heavy cards.
- Slash option descriptions stay short and lowercase-ish where appropriate.

## Agent workflow

- Before writing a message, read `embed/embed.go`, `commands/core.go`, and at
  least one builtin response path such as cleanup or moderation.
- Match the existing helper and layout for that feature. Do not invent a new
  response format or merely shorten plain text.
- Preserve command behavior and permissions; change only copy and response format.
- Add or update tests for the changed title, color, description, and recovery
  path. Run the relevant package tests, vet, and build before claiming completion.
