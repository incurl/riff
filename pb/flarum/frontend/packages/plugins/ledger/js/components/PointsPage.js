// The `/points` page: a member's balance, level, history and the shop.
//
// The page is the READ side of the ledger. Every number on it comes from
// the SERVER's answer rather than from a local sum: the balance is the
// ledger's own total, and re-adding the history rows in the browser would
// be a second implementation of the accounting — one that a paged
// history cannot even compute, because it holds only the pages it loaded.
//
// # Two kinds of read, on purpose
//
// The BALANCE and the LEVEL are fetched with `app.request`, not through
// the store, because the store CACHES: a balance served from a cache is a
// balance that can be out of date the moment a reward settles, and this is
// the page a member checks it on. The HISTORY and the SHOP are ordinary
// paged collections and go through the store, which is what gives them
// their `links.next` for "load more".
//
// # The redemption
//
// A redemption sends an IDEMPOTENCY KEY, minted per attempt
// (`newIdempotencyKey`). The server requires it and refuses a request
// without one, because a server-generated key would make a retried
// request a SECOND redemption — only the client knows whether two clicks
// were one intention.
//
// The button is disabled when the member cannot afford the privilege, so
// the common refusal is not a round trip. That is a courtesy, not the
// check: the server re-checks the balance against the ledger and answers
// 422 if the client was wrong, and the page shows that message.
import app from 'flarum/forum/app';
import Page from 'flarum/common/components/Page';
import PageStructure from 'flarum/forum/components/PageStructure';
import LoadingIndicator from 'flarum/common/components/LoadingIndicator';
import Button from 'flarum/common/components/Button';

import {
  actionLabel,
  canAfford,
  formatEntryAmount,
  formatPoints,
  newIdempotencyKey,
  privilegeLabel,
  progressPercent,
} from '../utils/points';

const PAGE_LIMIT = 20;

/** The privileges whose redemption needs a value from the member. */
const PRIVILEGES_WITH_VALUE = { custom_title: 'Your title' };

export default class PointsPage extends Page {
  oninit(vnode) {
    super.oninit(vnode);

    this.bodyClass = 'App--points';

    // The page needs an account: every route behind it answers 401 for a
    // guest, so sending them home is kinder than rendering a page of
    // zeros that cannot be acted on.
    if (!app.session.user) {
      m.route.set('/');
      return;
    }

    this.balance = null;
    this.level = null;
    this.privileges = [];
    this.entries = [];
    this.freezes = [];

    this.loading = true;
    this.loadingHistory = false;
    this.hasMoreHistory = false;
    this.redeeming = '';
    this.error = '';

    // The editable value per privilege key (the custom title's text).
    this.values = {};

    this.refresh();
  }

  /** The forum's API root, e.g. `/forum/api`. */
  apiUrl() {
    return app.forum.attribute('apiUrl');
  }

  refresh() {
    this.loading = true;
    this.error = '';

    return Promise.all([this.loadBalance(), this.loadLevel(), this.loadPrivileges(), this.loadHistory(), this.loadFreezes()])
      .catch((error) => {
        this.error = this.errorMessage(error);
      })
      .then(() => {
        this.loading = false;
        m.redraw();
      });
  }

  /** The authoritative numbers, read fresh. */
  loadBalance() {
    return app.request({ url: this.apiUrl() + '/ledger/balance' }).then((payload) => {
      this.balance = payload?.data?.attributes || null;
    });
  }

  loadLevel() {
    return app.request({ url: this.apiUrl() + '/ledger/level' }).then((payload) => {
      this.level = payload?.data?.attributes || null;
    });
  }

  loadPrivileges() {
    return app.store.find('ledger-privileges', {}, { payloadType: 'api' }).then((results) => {
      this.privileges = results;
    });
  }

  loadHistory(offset = 0) {
    this.loadingHistory = offset === 0;

    return app.store
      .find('ledger-entries', { page: { offset, limit: PAGE_LIMIT } }, { payloadType: 'api' })
      .then((results) => {
        if (offset === 0) this.entries = [];
        this.entries.push(...results);

        // Trust the API's order rather than re-sorting: sorting each page
        // as it arrives interleaves it with the ones already loaded.
        this.hasMoreHistory = Boolean(results.payload?.links?.next);
      })
      .catch(() => {
        this.hasMoreHistory = false;
      })
      .then(() => {
        this.loadingHistory = false;
        m.redraw();
      });
  }

  loadMoreHistory() {
    return this.loadHistory(this.entries.length);
  }

  loadFreezes() {
    return app.store
      .find('ledger-freezes', { filter: { status: 'frozen' } }, { payloadType: 'api' })
      .then((results) => {
        this.freezes = results;
      })
      .catch(() => {
        this.freezes = [];
      });
  }

  /** Redeem one privilege. */
  redeem(privilege) {
    const key = privilege.privilege();

    this.redeeming = key;
    this.error = '';

    return app
      .request({
        method: 'POST',
        url: this.apiUrl() + '/ledger/redeem',
        body: {
          privilege: key,
          value: this.values[key] || '',
          idempotencyKey: newIdempotencyKey(key),
        },
      })
      .then(() => {
        // Re-read rather than patching the local numbers: the redemption
        // moved value through the ledger, and the page shows the ledger.
        return this.refresh();
      })
      .catch((error) => {
        this.error = this.errorMessage(error);
      })
      .then(() => {
        this.redeeming = '';
        m.redraw();
      });
  }

  errorMessage(error) {
    // The server's detail is the useful part ("You do not have enough
    // points for that."), and the JSON:API error document carries it.
    const detail = error?.response?.errors?.[0]?.detail;

    return detail || app.translator.trans('flarum-ledger.forum.error');
  }

  view() {
    if (!app.session.user) return null;

    return (
      <PageStructure className="PointsPage" hero={() => this.hero()} sidebar={() => this.sidebar()} loading={this.loading}>
        {this.loading ? <LoadingIndicator /> : this.content()}
      </PageStructure>
    );
  }

  hero() {
    return (
      <header className="Hero PointsPage-hero">
        <div className="container">
          <h1 className="PointsPage-title">{app.translator.trans('flarum-ledger.forum.page.title')}</h1>
        </div>
      </header>
    );
  }

  sidebar() {
    return null;
  }

  content() {
    return (
      <div className="container PointsPage-content">
        {this.error ? <div className="Alert Alert--error PointsPage-error">{this.error}</div> : null}
        {this.balanceSection()}
        {this.levelSection()}
        {this.privilegesSection()}
        {this.freezesSection()}
        {this.historySection()}
      </div>
    );
  }

  balanceSection() {
    if (!this.balance) return null;

    // Four LITERAL `trans()` calls rather than a label keyed by a variable:
    // `clientTranslationKeys.test.js` reads literal keys out of the source,
    // so a key held in an array is a key nothing checks for a typo.
    const rows = [
      [app.translator.trans('flarum-ledger.forum.balance.available'), this.balance.available],
      [app.translator.trans('flarum-ledger.forum.balance.frozen'), this.balance.frozen],
      [app.translator.trans('flarum-ledger.forum.balance.earned'), this.balance.totalIn],
      [app.translator.trans('flarum-ledger.forum.balance.spent'), this.balance.totalOut],
    ];

    return (
      <section className="PointsPage-section PointsPage-balance">
        <div className="PointsPage-balance-figure">
          <span className="PointsPage-balance-amount">{formatPoints(this.balance.balance)}</span>
        </div>
        <dl className="PointsPage-balance-breakdown">
          {rows.map(([label, value]) => (
            <div className="PointsPage-balance-row" key={label}>
              <dt>{label}</dt>
              <dd>{formatPoints(value)}</dd>
            </div>
          ))}
        </dl>
      </section>
    );
  }

  levelSection() {
    if (!this.level) return null;

    const percent = progressPercent(this.level.progress);

    return (
      <section className="PointsPage-section PointsPage-level">
        <h2 className="PointsPage-heading">{app.translator.trans('flarum-ledger.forum.level.current', { level: this.level.level })}</h2>
        <p className="PointsPage-level-name" style={{ color: this.level.color || undefined }}>
          {this.level.icon ? <i className={this.level.icon} /> : null} {this.level.name}
        </p>

        <div className="PointsPage-progress" role="progressbar" aria-valuenow={percent} aria-valuemin="0" aria-valuemax="100">
          <div className="PointsPage-progress-bar" style={{ width: percent + '%' }} />
        </div>

        <p className="PointsPage-level-next">
          {this.level.toNext > 0
            ? app.translator.trans('flarum-ledger.forum.level.to_next', { points: formatPoints(this.level.toNext) })
            : app.translator.trans('flarum-ledger.forum.level.top')}
        </p>
      </section>
    );
  }

  privilegesSection() {
    const available = this.balance ? this.balance.available : 0;

    return (
      <section className="PointsPage-section PointsPage-privileges">
        <h2 className="PointsPage-heading">{app.translator.trans('flarum-ledger.forum.privileges.heading')}</h2>

        {this.privileges.length === 0 ? (
          <p className="PointsPage-empty">{app.translator.trans('flarum-ledger.forum.privileges.empty')}</p>
        ) : (
          <ul className="PointsPage-privilege-list">
            {this.privileges.map((privilege) => this.privilegeRow(privilege, available))}
          </ul>
        )}
      </section>
    );
  }

  privilegeRow(privilege, available) {
    const key = privilege.privilege();
    const affordable = canAfford(available, privilege.cost(), privilege.enabled());
    const takesValue = Object.prototype.hasOwnProperty.call(PRIVILEGES_WITH_VALUE, key);
    const busy = this.redeeming === key;

    return (
      <li className="PointsPage-privilege" key={key}>
        <div className="PointsPage-privilege-info">
          <span className="PointsPage-privilege-name">{privilegeLabel(key)}</span>
          <span className="PointsPage-privilege-cost">{formatPoints(privilege.cost())}</span>
        </div>

        {takesValue ? (
          <input
            className="FormControl PointsPage-privilege-value"
            type="text"
            placeholder={PRIVILEGES_WITH_VALUE[key]}
            disabled={!affordable || busy}
            value={this.values[key] || ''}
            oninput={(event) => {
              this.values[key] = event.target.value;
            }}
          />
        ) : null}

        <Button
          className="Button PointsPage-privilege-redeem"
          disabled={!affordable || busy}
          loading={busy}
          onclick={() => this.redeem(privilege)}
        >
          {affordable ? app.translator.trans('flarum-ledger.forum.privileges.redeem') : app.translator.trans('flarum-ledger.forum.privileges.too_expensive')}
        </Button>
      </li>
    );
  }

  freezesSection() {
    if (this.freezes.length === 0) return null;

    return (
      <section className="PointsPage-section PointsPage-freezes">
        <h2 className="PointsPage-heading">{app.translator.trans('flarum-ledger.forum.freezes.heading')}</h2>

        <ul className="PointsPage-freeze-list">
          {this.freezes.map((freeze) => (
            <li className="PointsPage-freeze" key={freeze.id()}>
              <span className="PointsPage-freeze-privilege">{privilegeLabel(freeze.privilege()) || freeze.businessOrder()}</span>
              <span className="PointsPage-freeze-amount">{formatPoints(freeze.amount())}</span>
            </li>
          ))}
        </ul>
      </section>
    );
  }

  historySection() {
    return (
      <section className="PointsPage-section PointsPage-history">
        <h2 className="PointsPage-heading">{app.translator.trans('flarum-ledger.forum.history.heading')}</h2>

        {this.loadingHistory ? (
          <LoadingIndicator />
        ) : this.entries.length === 0 ? (
          <p className="PointsPage-empty">{app.translator.trans('flarum-ledger.forum.history.empty')}</p>
        ) : (
          <table className="PointsPage-history-table">
            <tbody>
              {this.entries.map((entry) => (
                <tr className="PointsPage-history-row" key={entry.id()}>
                  <td className="PointsPage-history-amount">{formatEntryAmount({ amount: entry.amount(), direction: entry.direction() })}</td>
                  <td className="PointsPage-history-action">{actionLabel(entry.actionType())}</td>
                  <td className="PointsPage-history-note">{entry.remark()}</td>
                  <td className="PointsPage-history-date">{this.formatDate(entry.createdAt())}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}

        {this.hasMoreHistory ? (
          <Button className="Button PointsPage-history-more" loading={this.loadingHistory} onclick={() => this.loadMoreHistory()}>
            {app.translator.trans('flarum-ledger.forum.history.load_more')}
          </Button>
        ) : null}
      </section>
    );
  }

  /**
   * A date, rendered in the reader's own locale.
   *
   * `createdAt()` is a real `Date` (the model transforms it), and an
   * ABSENT date comes back as `null` rather than an invalid Date — the
   * model's transform returns the value unchanged when it is null, which
   * is why this checks for a function and a truthy result rather than
   * calling `toLocaleString` on whatever it gets.
   */
  formatDate(value) {
    if (!value || typeof value.toLocaleString !== 'function') return '';

    return value.toLocaleString();
  }
}
