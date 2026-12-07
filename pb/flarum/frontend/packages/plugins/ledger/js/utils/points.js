// The Points Ledger extension's PURE arithmetic and labelling.
//
// Everything here is a plain function over plain values, so it can be
// unit-tested without a booted app, a store or a rendered vnode — which
// is what lets the interesting decisions (what does an amount MEAN, may
// this member afford that) be pinned rather than eyeballed in a browser.
//
// The rule the rest of the bundle follows: the SERVER decides, and this
// module only presents. `canAfford` exists so a button can be disabled
// before a request that would answer 422, not to replace the server's
// own check — the redemption route re-checks the balance against the
// ledger, and a client that lied here would be refused there.

/**
 * Format a whole number of points for display.
 *
 * Points are INTEGERS on the server (`PointsPrecision` is 0), so the
 * formatter never shows a fractional part: a "1.0" beside a "2" reads
 * as two different units. Grouping is done by hand rather than with
 * `toLocaleString`, because that follows the BROWSER's locale — an
 * instance whose forum is in one language would render one member's
 * balance differently from another's depending on their machine.
 */
export function formatPoints(amount) {
  const value = Math.trunc(Number(amount) || 0);
  const sign = value < 0 ? '-' : '';
  const digits = String(Math.abs(value));

  let grouped = '';
  for (let i = 0; i < digits.length; i++) {
    // A separator every three digits, counted from the RIGHT.
    const fromRight = digits.length - i;
    grouped += digits[i];
    if (fromRight > 1 && fromRight % 3 === 1) grouped += ',';
  }

  return sign + grouped;
}

/**
 * The signed amount of a ledger entry, as the reader's own movement.
 *
 * The server sends a POSITIVE amount and a DIRECTION, so the sign is
 * derived rather than trusted: a debit took points away and shows as
 * negative. Deriving it here means the two halves cannot disagree — an
 * entry whose direction says `debit` but whose amount is shown without a
 * sign is a statement about somebody's points that is simply wrong.
 */
export function signedAmount(entry) {
  const amount = Math.trunc(Number(entry?.amount) || 0);

  return entry?.direction === 'debit' ? -amount : amount;
}

/** A ledger entry's amount, rendered with its sign and grouped. */
export function formatEntryAmount(entry) {
  const signed = signedAmount(entry);
  const body = formatPoints(Math.abs(signed));

  return (signed < 0 ? '−' : '+') + body;
}

/**
 * Turn a machine action type into a readable label.
 *
 * The server's action types are stable identifiers (`create_post`),
 * never display strings — they are part of the ledger's on-disk
 * contract, so they cannot be renamed to suit a label. The label is
 * therefore derived here, and an UNKNOWN type falls back to the raw
 * identifier with its underscores turned into spaces rather than to an
 * empty cell: a row the reader cannot identify is worse than one that
 * says `future_action`.
 */
export function actionLabel(actionType) {
  const raw = String(actionType || '').trim();
  if (!raw) return '';

  const words = raw.replace(/_/g, ' ');

  return words.charAt(0).toUpperCase() + words.slice(1);
}

/**
 * A privilege's readable name.
 *
 * Same reasoning as `actionLabel`: `pin_discussion` is an identifier.
 */
export function privilegeLabel(privilege) {
  return actionLabel(privilege);
}

/**
 * May a member with `available` points buy something that costs `cost`?
 *
 * A disabled privilege is never affordable — an operator sets a cost to
 * zero to take it out of the shop, and a zero cost that read as "free"
 * would be worse than the control not being offered.
 */
export function canAfford(available, cost, enabled = true) {
  if (!enabled) return false;

  const price = Math.trunc(Number(cost) || 0);
  if (price <= 0) return false;

  return Math.trunc(Number(available) || 0) >= price;
}

/**
 * A level's progress towards the next one, as a percentage 0..100.
 *
 * The server sends a fraction 0..1 (`progress`), and it sends 1 at the
 * top of the ladder where there is nothing left to reach. The clamp is
 * not decorative: a bar wider than its container is the shape a broken
 * progress value takes, and it is silent.
 */
export function progressPercent(progress) {
  const fraction = Number(progress);
  if (!Number.isFinite(fraction)) return 0;

  return Math.max(0, Math.min(100, Math.round(fraction * 100)));
}

/**
 * A fresh idempotency key for one redemption attempt.
 *
 * **THE KEY IS REQUIRED, AND IT IS THE CLIENT'S JOB.** The server refuses
 * a redemption without one, because a generated-on-the-server key would
 * make a retried request a SECOND redemption — and only the client knows
 * whether two clicks are one intention. So the key is minted per click:
 * a double-submit of one click reuses it (a no-op), and a second,
 * deliberate click mints a new one (a real second redemption).
 *
 * `getRandomValues` is preferred over `Math.random` because it is present
 * in every browser this frontend supports; the fallback exists for a
 * non-browser environment (jsdom in a unit test) and is only reached
 * there.
 */
export function newIdempotencyKey(prefix = 'redeem') {
  const crypto = globalThis.crypto;

  let token;

  if (crypto && typeof crypto.randomUUID === 'function') {
    token = crypto.randomUUID();
  } else if (crypto && typeof crypto.getRandomValues === 'function') {
    const bytes = new Uint8Array(16);
    crypto.getRandomValues(bytes);
    token = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
  } else {
    token = String(Date.now()) + String(Math.random()).slice(2);
  }

  return prefix + ':' + token;
}
