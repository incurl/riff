# Mail

One mailer for the whole instance: PocketBase's. The forum's admin page, the
memos settings page and PocketBase's own system mail (password resets) all write
and read the same `app.Settings().SMTP` + `Meta` sender, and every message
travels the same `app.NewMailClient()`. There is no second transport.

This document is the reference for **how the wiring fits together**, **what an
operator and a member actually do**, and **what each email says**.

---

## 1. The wiring

```
        WRITERS (admin surfaces)                    STORAGE
┌───────────────────────────────┐      ┌────────────────────────────────┐
│ memos  Settings → Notification│─────▶│ app.Settings().SMTP (host,     │
│  pb/connect/instance_settings │      │   port, user, pass, TLS, auth) │
├───────────────────────────────┤      │ app.Settings().Meta (sender)   │
│ forum  Admin → Mail           │─────▶│                                │
│  pb/flarum/api/mail.go        │      │ PocketBase `_params` row,      │
└───────────────────────────────┘      │ reloaded after every save      │
                                       └────────────────────────────────┘
                                                    │
        READERS (triggers)                          ▼
┌────────────────────────────────────┐  ┌───────────────────────────────┐
│ notifications        (memos inbox) │─▶│ pb/hooks EmailDispatcher      │
│ forum_notifications  (forum)       │  │   builds *mailer.Message      │
│  after-create hooks                │  │                               │
└────────────────────────────────────┘  └──────────────┬────────────────┘
              │ (the hook enqueues)                     │
              ▼                                         ▼
   ┌──────────────────────┐                  ┌───────────────────────┐
   │ pb/jobs EmailTask    │─── worker ──────▶│ app.NewMailClient()   │
   │  (durable, retried)  │                  │  .Send(message)       │
   └──────────────────────┘                  └───────────────────────┘
```

| Piece | File | Role |
| --- | --- | --- |
| The seam | `pb/mail/mail.go` | `Settings`, `FromInstanceSetting`, `FromNotificationSetting`, `FromApp`, `Apply`, `WithPreservedPassword`, `Configured`, `Client`, `ClientFor`, `Address`/`Addresses`, `DefaultFrom` |
| The memos form | `web/src/components/Settings/NotificationSection.tsx` → `pb/connect/instance_settings.go` (`UpdateInstanceSetting`, `TestInstanceEmailSetting`) | writes and tests the mailer |
| The forum form | `pb/flarum/api/mail.go` + `pb/flarum/routes.go::adminSettings` | writes, reads back, tests the mailer |
| The builders | `pb/hooks/notifications_email.go` (memos kinds), `pb/hooks/notifications_email_forum.go` (forum kinds) | one message per notification |
| The gates | `pb/hooks/notifications_email.go::prepareInboxEmail`, `pb/hooks/notifications_email_preferences.go` | decides whether a row is emailable at all |
| The trigger | `pb/hooks/notifications_email_wiring.go` | binds the after-create hook on BOTH notification tables and enqueues `EmailTask` |
| The queue | `pb/jobs/tasks.go::EmailTask`, `pb/jobs/workers.go` | durable delivery, five attempts with a one-minute backoff |
| Boot repair | `pb/hooks/mail_sync.go` | applies a stored memos setting to an **empty** mailer (upgrade path) |

There is no `internal/email` any more. Its `net/smtp` client, its
`use_ssl`/`use_tls` branches and its drop-on-full channel were a second transport
with a second configuration; the asynchrony it offered is `pb/jobs`, which is
durable and retried instead of best-effort.

---

## 2. Configuration: who writes, who wins

Both admin pages are **forms over the instance's mailer**, not separate
transports. The **last save wins**, which is the honest model for one instance:
an operator configures mail in one place, and PocketBase's dashboard shows the
same values.

### 2.1 The memos page (Settings → Notification)

| Form control | Written to | Notes |
| --- | --- | --- |
| Email notifications (switch) | `SMTP.Enabled` | off = no mail at all, and **no `sendmail` fallback** |
| SMTP host | `SMTP.Host` | required when enabled |
| SMTP port | `SMTP.Port` | 1–65535; empty falls back to 587 |
| SMTP username | `SMTP.Username` | |
| SMTP password (`INPUT_ONLY`) | `SMTP.Password` | **blank keeps the stored one** (see 2.3) |
| From email | `Meta.SenderAddress` | the envelope sender of every message |
| From name | `Meta.SenderName` | the display name on the From header |
| Reply-to | *not* a PocketBase setting | attached per message as a `Reply-To` header by the dispatcher |
| Use TLS | `SMTP.TLS = false` | **STARTTLS** — the plain connection upgrades if the server offers it |
| Use SSL | `SMTP.TLS = true` | **implicit TLS** (SMTPS, usually 465) |

The two switches are mutually exclusive in the UI, which is exactly right:
PocketBase has ONE `TLS` flag. Mapping `use_tls` onto it dials a 587 server with
TLS and every send fails; leaving `use_ssl` unmapped sends plaintext to 465.

**The page READS the live mailer too** (`pb/connect/instance_settings.go::withLiveMailer`),
including on the path where no `instance_settings` row exists at all — which is
the state of an instance configured from the forum. Without that overlay the form
rendered empty and the page said "not configured" on an instance that was
sending, and saving it would have written blanks over a working relay. The
password is never copied back: it is `INPUT_ONLY`, PocketBase masks it, and a
blank value keeps the stored one (§2.3 rule 2).

### 2.2 The forum's page (Admin → Mail)

`GET /forum/api/mail/settings` advertises **one driver**, `smtp`, with the five
fields the admin app renders a form for:

| Form setting | Written to | Notes |
| --- | --- | --- |
| `mail_driver` | chooses the driver | only `smtp` is honoured; `mail` (sendmail) and `log` are not offered, because this port has no sendmail binary and a `log` driver would silently swallow mail |
| `mail_from` | `Meta.SenderAddress` | **only written when PocketBase will accept it** (`mail.SenderUsable`). Upstream's default `noreply@localhost` is REFUSED by PocketBase's `is.EmailFormat` (a bare hostname has no dotted domain), so the payload publishes an EMPTY default and an unusable value keeps the instance's current sender |
| `mail_format` | *nothing* | PocketBase's mailer always sends multipart (text + HTML); the setting is accepted so the form round-trips |
| `mail_host` | `SMTP.Host` | |
| `mail_port` | `SMTP.Port` | |
| `mail_username` | `SMTP.Username` | |
| `mail_password` | `SMTP.Password` | never shown: PocketBase **masks** it in every serialisation |
| `mail_encryption` | `SMTP.TLS` | `ssl` = implicit TLS; `tls`/`none` = opportunistic STARTTLS |

The form does not start empty on an instance that is already sending: the admin
boot payload fills the non-secret fields from the **live** mailer, so a second
visit shows the relay it is about to save. Only a **configured** mailer is
copied — PocketBase's default settings carry a placeholder host
(`smtp.example.com`) with the mailer disabled, and mirroring that would make a
fresh instance's first save enable a mailer pointing at a host nobody owns.

**The live mailer WINS over the forum's stored `mail_*` rows**, not the other way
round (`pb/flarum/routes.go::adminSettings` applies the read-through *after* the
stored merge). Those rows are written by this very form, so they hold what the
form said last time rather than what `app.NewMailClient()` dials — and letting
them win made the page show the old relay, and the next save write it back.

### 2.3 Three rules that keep the configuration sane

1. **An enabled mailer without a host is stored DISABLED.** PocketBase's
   validation refuses the pair, and a save that fails is worse than an inert
   mailer: the operator fills the form in top-to-bottom. It also keeps the
   `sendmail` fallback away, which this instance never wants.
2. **A blank password keeps the stored one, while the relay is unchanged**
   (`mail.WithPreservedPassword`). The memos field says so in its own help text;
   PocketBase masks the password so the forum's field cannot show it. A *changed*
   host with no password means "this relay needs no auth", because carrying the
   old credential to a server the operator just typed would hand it over.
3. **The sender identity is only written when it is USABLE, and only when the
   mailer is enabled** (`mail.SenderUsable`, which is PocketBase's own
   `is.EmailFormat`). A disabled mailer needs no sender; and an address the
   validator refuses must never be written, because `app.Save` then fails and the
   WHOLE save is lost. That is not hypothetical: the Mail page posts every setting
   it renders, including `mail_from`, so with upstream's `noreply@localhost` as the
   default every save of the form answered
   `422 meta: (senderAddress: must be a valid email address.)` — the relay was
   never stored, and the page's "send test email" button then reported *mail is not
   configured* on a form that had been filled in correctly. An unusable value
   keeps the instance's current sender rather than blanking it: `SenderAddress` is
   required, so blanking is a second way to fail the same save.

### 2.4 The upgrade path

An instance upgraded from a binary that predates this wiring has its mail
configuration only as an `instance_settings` row. `pb/hooks/mail_sync.go` applies
that row **at boot, and only to an EMPTY mailer** — an existing PocketBase
configuration (written here, via the forum, or by hand in the dashboard) is never
overwritten.

---

## 3. User interactions

### 3.1 Administrator — memos: Settings → Notification

1. Flip **Email notifications** on; fill host, port and from-email (required),
   and optionally username, password, from-name, reply-to and TLS/SSL.
2. **Test** works **before saving**. The button sends the form's values to
   `TestInstanceEmailSetting`, which builds a client from them directly and
   persists **nothing** — testing a draft cannot reconfigure the instance. The
   answer is the provider's own: success toasts the recipient, failure shows the
   SMTP error (unreachable relay, bad credentials, a refused sender).
3. **Save** writes the `instance_settings` row *and* the instance's mailer, so
   the values appear in PocketBase's dashboard and its own system mail uses them
   too.
4. No restart is needed: PocketBase reloads its settings after the save, so the
   very next send uses the new values.

### 3.2 Administrator — forum: Admin → Mail

1. The page opens with the live relay (host, port, username, encryption) and the
   stored sender. The password field is empty by design and says nothing about
   whether one is stored.
2. **Save** posts the changed settings. A save that touches any `mail_*` key
   writes the mailer; one that does not (the forum title, say) leaves it alone.
   A rejected value comes back as a **422 carrying PocketBase's own reason**, not
   a generic failure.
3. **Send test email** posts to `/forum/api/mail/test` and is disabled while the
   form has unsaved changes — it tests what is SAVED, and a message from a relay
   the operator is about to replace would be misleading. With no mailer
   configured it answers **403** ("Mail is not configured…"), because a success
   alert for a message that never left is worse than no button.

### 3.3 Member — forum notification preferences

Each notification kind declares the channels it uses, and the settings grid
renders a checkbox per (kind, channel) from `notify_{kind}_{channel}`:

* `notify_postLiked_alert` — the bell.
* `notify_postLiked_email` — the mail.

Both default to **ON** and both are published on the user resource (the grid
disables a key the resource does not name). A reader who keeps the bell and turns
email off receives no mail; a reader who turns the kind off entirely receives
nothing, because the row itself is only written when the bell is on — there is
one inbox list, and a row nobody wants to see would still appear in it. (Upstream
keeps the row regardless; this port's inbox *is* the row.)

**Deviation, recorded:** upstream's `flarum/likes` declares `['alert']` only, so a
like never emails there. Here the like declares **both** channels, because the
forum's mail is wired and a message a member cannot switch off is worse than no
message — the declaration is what puts the email checkbox on the settings page.

---

## 4. Mail templates

Every message is **plain text** (`text/plain`, no HTML alternative), sent as
`<Meta.SenderName> <Meta.SenderAddress>`, with `Reply-To` set to the memos page's
reply-to when one is configured. The bodies are deliberately short and contain
exactly one link, because a notification's job is to take the reader to the
thing.

### 4.1 The memos inbox (`pb/hooks/notifications_email.go`)

The trigger is the after-create hook on `notifications`; the row's `type` chooses
the builder, and the row's `payload` (a proto JSON document) supplies the names.

#### `SPACE_INVITATION` — "you were invited to a Space"

| | |
| --- | --- |
| Written by | the space-membership hooks (`pb/hooks/notifications.go`) when an administrator invites somebody |
| Subject | `[Riff] <inviter> invited you to join "<space title>"` |
| Link | `<instanceURL>/inbox` (accept/decline in one click) |
| Suppressed when | the payload has no space, or the instance URL is unset |

```
Hi <name>,

<inviter> invited you to join the Space "<title>" as <a member|an administrator>.

Review the invitation in Riff:
<instanceURL>/inbox

You are receiving this because an administrator of this Space invited you.
```

#### `MEMO_COMMENT` — "somebody commented on your memo"

| | |
| --- | --- |
| Written by | the memo-relation hook when a comment is created on a memo |
| Subject | `[Riff] <commenter> commented on your memo` |
| Link | `<instanceURL>/memos/<parent memo id>#<comment id>` |
| Suppressed when | either memo is gone, or either is not visible to the receiver (`PUBLIC`/`PROTECTED` only — the conservative rule documented on `memoVisibleTo`) |

```
Hi <name>,

<commenter> commented on your memo.

Open in Riff:
<instanceURL>/memos/<parentID>#<commentID>

You are receiving this because you own this memo.
```

#### `MEMO_MENTION` — "you were mentioned"

| | |
| --- | --- |
| Written by | the mention scan on memo create/update (`@username`, deduplicated against the previous content) |
| Subject | `[Riff] <author> mentioned you in a memo` |
| Link | `<instanceURL>/memos/<memo id>` |
| Suppressed when | the memo — or the `related_memo` parent, when the mention was posted in a comment — is gone or not visible to the receiver |

```
Hi <name>,

<author> mentioned you in a memo.

Open in Riff:
<instanceURL>/memos/<memoID>

You are receiving this because you were mentioned in this memo.
```

### 4.2 The forum (`pb/hooks/notifications_email_forum.go`)

The trigger is the same after-create hook, on `forum_notifications` instead. That
table carries a **subject**, an **excerpt**, the **discussion**, the **post** and
the **`from_user`** as columns rather than a memos payload, and every forum kind
shares that shape — so ONE builder covers a like, a reply and a future mention,
and a new kind needs no change here.

| | |
| --- | --- |
| Subject | `[Riff] <subject>`, or `[Riff] You have a new notification` when the row carries none |
| Link | `<instanceURL><forumBasePath>/d/<discussion id>` — the route accepts the id, which is what the row holds |
| Suppressed when | both subject and excerpt are empty (a row with nothing to say), the discussion id is missing, or the member turned `notify_{kind}_email` off |

```
Hi <name>,

<from_user's display name> wrote:

<subject>

<excerpt>

Open the discussion:
<instanceURL><forumBasePath>/d/<discussionID>

You are receiving this because of your notification settings for this forum.
```

Today the only kind that exists is `postLiked` ("<liker> liked your post"),
written by `pb/flarum/plugins/likes`. See §3.3 for why it declares an email
channel here and not upstream.

### 4.3 Test emails

| Source | Subject | Body | Recipient |
| --- | --- | --- | --- |
| memos **Test** button | `[Riff] Test email` | `This is a test email from your Riff notification settings.` | `recipient_email`, else the administrator's own address |
| forum **Send test email** button | `[Riff] Test email from the forum` | `This is a test email sent from the forum's Mail settings page.` | the signed-in administrator |

Both are sent **synchronously** and their provider error is returned to the
caller: a test email whose result arrives later cannot tell the operator it
failed. The forum's button is **disabled while the form has unsaved changes**
(upstream's `MailPage` does that), so it always tests the SAVED configuration —
which is why a save that fails is indistinguishable, from the operator's chair,
from a mailer that cannot send.

### 4.4 Not ours

PocketBase sends its own system mail through the same mailer — password resets,
email verification, email-change confirmation. Those templates belong to
PocketBase, and this port neither overrides nor documents them here; the only
thing shared is the transport and the sender, which is the point of the whole
arrangement.

---

## 5. What suppresses a message

`prepareInboxEmail` runs these in order. A nil message with a nil error means
"nothing to send" — the row stays in the inbox and the queue task **succeeds**,
because retrying could never change the answer.

1. No notification row (deleted between the write and the worker) → done.
2. The mailer is not **configured** (`Enabled` + host + port) → done.
3. `RIFF_INSTANCE_URL` is empty → done, with a warning naming the row (the links
   would be broken, and this is the single switch that disables the email side).
4. The receiver has no email address → done.
5. The receiver turned the kind's EMAIL channel off (`notify_{kind}_email`) →
   done.
6. The builder has nothing to render (deleted or hidden memo, no subject, no
   discussion, an unknown memos payload) → done.
7. Anything else — an SMTP failure — is an **error**, which is what the queue
   retries (five attempts, one minute apart) and what the `pb/jobs` dashboard
   shows.

---

## 6. Delivery: the queue and the inline path

The after-create hook enqueues `pb/jobs.EmailTask{NotificationID, Collection}`.
The collection is part of the payload because there are **two** notification
tables: an id alone would make the worker guess, and guessing wrong is a silent
no-op. An empty `Collection` means `notifications`, so a task queued by a binary
that predates the field still delivers.

The task is durable (PocketBase's own SQLite), retried with a one-minute backoff
and visible at `<forum base path>/queue`. A bare test app installs no queue, and
there the hook falls back to the inline, best-effort dispatch — which is why the
existing dispatcher tests keep their meaning without booting a worker pool. Both
paths call the same `prepareInboxEmail`, so they cannot disagree about what is
emailable.

---

## 7. Failure modes this wiring is written against

Each of these looks fine when it is wrong:

* **`use_tls` mapped onto PocketBase's `TLS`.** The flag means IMPLICIT TLS, so a
  587 server is dialled with TLS and the handshake fails.
* **An enabled mailer with no host.** PocketBase's validation refuses it; a save
  that fails is worse than an inert mailer, so it is normalised to disabled.
* **A second visit to either form.** The password cannot be read back (memos
  marks it `INPUT_ONLY`, PocketBase masks it), so a save that blanked it would
  break auth silently. `WithPreservedPassword` keeps it while the relay is
  unchanged.
* **A partial forum save.** The form submits only some keys, so the save is
  merged over the stored rows — and those arrive as `types.JSONRaw`, so a reader
  that handles only Go strings sees `mail_host` as empty and disables the
  mailer.
* **The forum's placeholder host.** PocketBase's defaults ship
  `smtp.example.com` with the mailer off; copying it into the form would enable a
  relay nobody owns on the first save.
* **`noreply@localhost` as the sender.** PocketBase validates
  `Meta.SenderAddress` as an email address, so the identity is only written when
  the mailer is enabled.
* **One notification table.** The forum writes `forum_notifications`; a worker
  that only knows `notifications` reports success and sends nothing.

---

## 8. Verifying

```bash
go test -count=1 ./pb/mail/                     # mapping, TLS split, Apply, password rule, stored row
go test -count=1 ./pb/jobs/                     # the queue, including the email task's collection
go test -count=1 -run 'TestEmailDispatcher|TestNotificationEmailAllowed' ./pb/hooks/
                                                # templates against a fake SMTP server, the forum builder, the preference
go test -count=1 -run 'TestUpdateInstanceSetting_|TestTestInstanceEmailSetting_' ./pb/connect/
                                                # the memos page: mirror, password kept, draft not saved
go test -count=1 -run 'TestAdmin_Mail|TestAdmin_SavingMail|TestAdmin_TestMail|TestAdmin_AFreshInstance' ./pb/flarum/
                                                # the Mail page: shape, save, test send, fresh instance
```

The forum's end-to-end test (`TestAdmin_TestMailSendsThroughTheInstanceMailer`)
drives a real SMTP socket from a `POST /forum/api/mail/test`, which is the only
layer that proves the form, the mailer and the transport agree.

