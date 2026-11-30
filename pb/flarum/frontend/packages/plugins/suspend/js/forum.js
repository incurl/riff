// The Suspend extension's forum initialiser.
//
// It mirrors the parts of upstream `flarum/suspend` that this port serves:
// a suspended badge on the account, a moderation control that opens the
// suspend dialog, and the suspension notice shown to a suspended account.
//
// The dialog collects a duration, an optional reason (moderators only) and
// an optional message for the account. The backend owns the rules — who may
// suspend, that an administrator cannot be suspended, that a suspension
// revokes every group permission — so the UI only reflects `canSuspend`.
import app from 'flarum/forum/app';
import { extend as extendMethod } from 'flarum/common/extend';
import User from 'flarum/common/models/User';
import UserControls from 'flarum/forum/utils/UserControls';
import Badge from 'flarum/common/components/Badge';
import Button from 'flarum/common/components/Button';
import FormModal from 'flarum/common/components/FormModal';
import Modal from 'flarum/common/components/Modal';

/** The forum's API root, e.g. `/forum/api`. */
function apiUrl() {
  return app.forum.attribute('apiUrl');
}

/** Whether an account is suspended. */
function suspendedUntil(user) {
  return user.attribute('suspendedUntil') || null;
}

/** Whether the caller may suspend the account. */
function canSuspend(user) {
  return !!user.attribute('canSuspend');
}

/**
 * The suspend dialog.
 *
 * The date is a plain text field rather than a date picker: the backend
 * accepts an RFC 3339 timestamp, and the components this port vendors do
 * not include a date picker. An empty value means "indefinitely".
 */
class SuspendUserModal extends FormModal {
  oninit(vnode) {
    super.oninit(vnode);

    this.user = this.attrs.user;
    this.reason = '';
    this.message = '';
    this.until = '';
  }

  className() {
    return 'SuspendUserModal Modal--small';
  }

  title() {
    return app.translator.trans('flarum-suspend.forum.suspend_user.title', { user: this.user });
  }

  content() {
    return (
      <div className="Modal-body">
        <div className="Form">
          <div className="Form-group">
            <label>{app.translator.trans('flarum-suspend.forum.suspend_user.suspended_until_label')}</label>
            <input
              className="FormControl"
              placeholder={app.translator.trans('flarum-suspend.forum.suspend_user.suspended_until_placeholder')}
              value={this.until}
              oninput={(e) => (this.until = e.target.value)}
            />
            <div className="helpText">{app.translator.trans('flarum-suspend.forum.suspend_user.suspended_until_help')}</div>
          </div>

          <div className="Form-group">
            <label>{app.translator.trans('flarum-suspend.forum.suspend_user.reason')}</label>
            <input className="FormControl" value={this.reason} oninput={(e) => (this.reason = e.target.value)} />
          </div>

          <div className="Form-group">
            <label>{app.translator.trans('flarum-suspend.forum.suspend_user.display_message')}</label>
            <textarea className="FormControl" value={this.message} oninput={(e) => (this.message = e.target.value)} />
          </div>

          <div className="Form-group">
            <Button className="Button Button--primary" type="submit" loading={this.loading}>
              {app.translator.trans('flarum-suspend.forum.suspend_user.submit_button')}
            </Button>
          </div>
        </div>
      </div>
    );
  }

  onsubmit(e) {
    e.preventDefault();

    this.loading = true;

    // An empty date is sent as an empty string, which the backend reads as
    // an indefinite suspension.
    app
      .request({
        method: 'POST',
        url: apiUrl() + '/users/' + this.user.id() + '/suspend',
        body: {
          data: {
            attributes: {
              suspendedUntil: this.until,
              suspendReason: this.reason,
              suspendMessage: this.message,
            },
          },
        },
      })
      .then((payload) => {
        this.user.pushAttributes(payload.data.attributes);
        app.modal.close();
        m.redraw();
      })
      .finally(() => {
        this.loading = false;
        m.redraw();
      });
  }
}

/**
 * The notice a SUSPENDED account sees, once per suspension.
 *
 * It is upstream's `SuspensionInfoModal`, opened by its
 * `checkForSuspension()` on boot: a suspended member is refused every write,
 * and without this the reason and the end date are invisible to the person
 * they apply to — the badge says "Suspended" and nothing says why or until
 * when. `suspendReason` and `suspendMessage` are published on the account's
 * OWN record (the user resource only carries them to the owner), so the
 * notice can be shown without a request.
 */
class SuspensionInfoModal extends Modal {
  className() {
    return 'SuspensionInfoModal Modal--small';
  }

  title() {
    return app.translator.trans('flarum-suspend.forum.suspension_info.title');
  }

  content() {
    // The server sends an RFC 3339 string; the notice reads as a date.
    const raw = suspendedUntil(this.attrs.user);
    const until = raw ? new Date(raw).toLocaleString() : null;
    const reason = this.attrs.user.attribute('suspendReason');
    const message = this.attrs.user.attribute('suspendMessage');

    return (
      <div className="Modal-body">
        <div className="Form">
          <div className="Form-group">
            <p>
              {until
                ? app.translator.trans('flarum-suspend.forum.suspension_info.limited', { date: until })
                : app.translator.trans('flarum-suspend.forum.suspension_info.indefinite')}
            </p>
          </div>

          {reason ? (
            <div className="Form-group">
              <label>{app.translator.trans('flarum-suspend.forum.suspension_info.reason_label')}</label>
              <p>{reason}</p>
            </div>
          ) : null}

          {message ? (
            <div className="Form-group">
              <label>{app.translator.trans('flarum-suspend.forum.suspension_info.message_label')}</label>
              <p>{message}</p>
            </div>
          ) : null}

          <div className="Form-group">
            <Button className="Button Button--primary" onclick={() => app.modal.close()}>
              {app.translator.trans('flarum-suspend.forum.suspension_info.dismiss_button')}
            </Button>
          </div>
        </div>
      </div>
    );
  }
}

/**
 * Show the notice once per suspension.
 *
 * The marker is the suspension's own end date, as upstream's is: a NEW
 * suspension ends at a different time, so it is a new notice, while a reload,
 * or a second visit on the same day, shows nothing.
 *
 * Everything is guarded: this runs during boot, and a throw here would abort
 * the boot for every extension registered after this one.
 */
function checkForSuspension() {
  const user = app.session.user;

  if (!user) return;

  const until = suspendedUntil(user);

  if (!until) return;

  // **AN EXPIRED SUSPENSION IS NOT A SUSPENSION.** The attribute is published
  // on every account (the badge reads it), and it is not cleared when the date
  // passes — so a date alone says "was suspended once". Showing the notice to
  // somebody whose suspension ended is telling them they are banned when they
  // are not.
  const ends = new Date(until);

  if (Number.isNaN(ends.getTime()) || ends.getTime() <= Date.now()) return;

  const key = 'flarum-suspend.suspension-info.' + user.id();

  try {
    if (window.localStorage && window.localStorage.getItem(key) === String(until)) return;
    window.localStorage.setItem(key, String(until));
  } catch (e) {
    // A storage-denied browser still gets the notice; it just is not
    // remembered.
  }

  app.modal.show(SuspensionInfoModal, { user });
}

/**
 * Reinstate an account.
 */
function unsuspend(user) {
  app
    .request({ method: 'DELETE', url: apiUrl() + '/users/' + user.id() + '/suspend' })
    .then((payload) => {
      user.pushAttributes(payload.data.attributes);
      m.redraw();
    })
    .catch(() => {});
}

export const extend = [
  {
    extend() {
      extendMethod(User.prototype, 'badges', function (badges) {
        if (!suspendedUntil(this)) return;

        badges.add(
          'suspended',
          <Badge
            type="suspended"
            icon="fas fa-ban"
            label={app.translator.trans('flarum-suspend.forum.user_badge.suspended_tooltip')}
            tabindex="0"
          />,
          30
        );
      });

      // The notice for the suspended account itself. It runs on boot, so it
      // is deferred a tick: `app.modal.show` redraws, and a redraw during the
      // extender loop would render a page whose components are not all bound
      // yet. Upstream defers for the same reason.
      setTimeout(() => {
        try {
          checkForSuspension();
        } catch (e) {
          // A notice that fails must not take the forum down.
        }
      }, 0);

      extendMethod(UserControls, 'moderationControls', function (items, user) {
        if (!canSuspend(user)) return;

        if (suspendedUntil(user)) {
          items.add(
            'unsuspend',
            <Button icon="fas fa-undo" onclick={() => unsuspend(user)}>
              {app.translator.trans('flarum-suspend.forum.user_controls.unsuspend_button')}
            </Button>
          );
          return;
        }

        items.add(
          'suspend',
          <Button icon="fas fa-ban" onclick={() => app.modal.show(SuspendUserModal, { user })}>
            {app.translator.trans('flarum-suspend.forum.user_controls.suspend_button')}
          </Button>
        );
      });
    },
  },
];
