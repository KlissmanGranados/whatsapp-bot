# whatsapp-bot

Approves GitLab merge requests from WhatsApp. Only contacts in an allowlist can send commands.

| Message | Effect |
|---|---|
| `/verificar <MR link>, <MR link>, ...` | Approves each merge request. If it already had the token user's approval, the approval is revoked and given again. |
| `/comandos` | Lists the commands with their documentation. |

Any other `/command` from an allowed contact gets a pointer to `/comandos`. Messages from everyone else are ignored, with no reply.

### Feedback and queue

Approvals run one at a time, in arrival order, across all chats. For each merge request the chat receives:

```
⏳ En cola: group/project!12 (2 por delante)       only when other approvals are pending
🔄 Aprobando group/project!12…
♻️ group/project!12 ya estaba aprobado: revocando y aprobando de nuevo…   only when re-approving
✅ Aprobado: group/project!12                       or ✅ Aprobado de nuevo / ❌ No se pudo aprobar …: <reason>
```

Invalid links in a `/verificar` list are reported in one message and skipped; the valid ones are still processed. The queue holds 100 approvals; beyond that the request is rejected with a message.

To know whether a merge request is already approved, the bot reads `GET /merge_requests/:iid/approvals` and compares it with the token user (`GET /user`).

## How it works

The bot runs as a linked device of your WhatsApp account (like WhatsApp Web), using [whatsmeow](https://github.com/tulir/whatsmeow). There is no LLM and no HTTP server: commands are parsed with a strict grammar.

```
cmd/whatsapp-bot     wiring
internal/whatsapp    whatsmeow adapter: QR login, sender resolution, ordered outbox
internal/bot         allowlist, stale-message guard, approval queue and feedback
internal/command     command and merge request link parsing
internal/gitlab      approvals REST client
internal/config      environment configuration
```

## Security model

- **Allowlist by phone number.** WhatsApp authenticates the sender, so the number cannot be spoofed by another user. If WhatsApp only provides the sender's LID, the bot maps it back to the number with whatsmeow's LID store. A sender it cannot resolve is ignored.
- **Only contacts can send commands.** Messages from your own account (including "Message yourself") are ignored. In a group, the allowlist is checked against the member who wrote the command, and the reply is visible to the whole group.
- **Numbers must match exactly what WhatsApp uses.** Some countries (for example Mexico `521…` and Argentina `549…`) have an extra digit in WhatsApp IDs. If an allowed contact is ignored, the log line `ignored command from a sender outside the allowlist` shows the number to put in `ALLOWED_SENDERS`.
- **Links are validated.** The link must use the same scheme and host (and base path) as `GITLAB_URL` and point to `/-/merge_requests/<iid>`. Anything else is rejected before GitLab is called.
- **Stale commands are dropped.** Commands older than `MAX_MESSAGE_AGE` (for example, ones delivered while the bot was offline) are not executed; the sender gets a notice to resend them.
- **The token stays on your GitLab host.** It is only sent over https, and redirects are never followed.
- **Approvals carry the token's identity.** Use a dedicated bot user, or a project/group access token, limited to the projects you need.
- **`store/` holds your WhatsApp session.** Treat it like a password.

whatsmeow is not an official WhatsApp API. Running it carries a small risk of the number being banned.

## Configuration

Copy `.env.example` to `.env` and fill it in:

| Variable | Required | Description |
|---|---|---|
| `GITLAB_URL` | yes | GitLab base URL, https only, e.g. `https://gitlab.com` |
| `GITLAB_TOKEN` | yes | Token with the `api` scope |
| `ALLOWED_SENDERS` | yes | Comma-separated phone numbers with country code, e.g. `+58 412 1234567,34600111222` |
| `MAX_MESSAGE_AGE` | no | Go duration, default `5m`; `0` disables the check |
| `STORE_DIR` | no | Session directory, default `store` |

## Run

With Docker:

```sh
cp .env.example .env   # then edit it
mkdir -p store         # otherwise Docker creates it owned by root and the bot cannot write
docker compose up -d --build
docker compose logs -f  # scan the QR code on first start
```

In WhatsApp, open **Settings → Linked devices → Link a device** and scan the code. The session is kept in `store/`, so you only scan once.

Without Docker (needs Go 1.26 and a C compiler for SQLite):

```sh
set -a; . ./.env; set +a
go run ./cmd/whatsapp-bot
```

## Test

```sh
go test -race ./...
```
