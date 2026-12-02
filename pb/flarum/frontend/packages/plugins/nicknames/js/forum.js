// The Nicknames extension's forum initialiser.
//
// It is upstream `flarum/nicknames`'s `js/src/forum/index.js`, and it
// registers THREE things:
//
//   - the "Change nickname" button on the account's settings page;
//   - the nickname field in the ADMIN's edit-account form;
//   - the `canEditNickname` model attribute.
//
// **THE SIGN-UP FORM IS NOT EXTENDED**, and that is deliberate: the forum
// document sets `allowSignUp` to false, so the sign-up link is behind a
// switch that is off and the form is unreachable (see
// `deviations.md` §"Not reachable, so not routes"). Upstream's extension
// asks a new member for a nickname there, and a control nobody can reach
// is a control that cannot be tested.
//
// EVERY ONE OF THEM IS GATED ON THE DRIVER being in force. The nickname
// is only a thing when the operator has chosen the nickname display-name
// driver — with the driver off, the nickname is a column nobody sees,
// and a form that asks for one would ask for something the server
// refuses.
//
// A Flarum extension bundle exports `{ extend: [...] }`. The boot shell loads
// the bundle, hands `flarum.extensions` to `app.bootExtensions`, and each
// entry's `extend(app, { name, exports })` runs before mount.
//
// NOTHING may touch `app.forum`, `app.session` or `app.store` at module scope:
// the shell runs `app.load(payload)`, then `app.bootExtensions(...)`, and only
// then `app.boot()` — and `app.boot()` is what assigns `app.forum` and
// `app.session`.
import app from 'flarum/forum/app';
import Extend from 'flarum/common/extenders';
import { extend as extendMethod } from 'flarum/common/extend';
import Button from 'flarum/common/components/Button';
import Stream from 'flarum/common/utils/Stream';
import extractText from 'flarum/common/utils/extractText';
import User from 'flarum/common/models/User';

import NicknameModal from './components/NicknameModal';

export const extend = [
  // The account's own flag: whether this reader may change THIS
  // account's nickname. Upstream registers it as a model attribute
  // (`Extend.Model(User).attribute('canEditNickname')`), and the
  // server sends it — so the button is offered exactly when the write
  // would be accepted.
  new Extend.Model(User).attribute('canEditNickname'),

  {
    extend() {
      // The account's settings page: a button that opens the dialog.
      extendMethod('flarum/forum/components/SettingsPage', 'accountItems', function (items) {
        if (app.forum.attribute('displayNameDriver') !== 'nickname') return;

        if (this.user.canEditNickname()) {
          items.add(
            'changeNickname',
            <Button className="Button" onclick={() => app.modal.show(NicknameModal)}>
              {app.translator.trans('flarum-nicknames.forum.settings.change_nickname_button')}
            </Button>
          );
        }
      });

      // The ADMIN's edit-account form: a nickname field.
      extendMethod('flarum/common/components/EditUserModal', 'oninit', function () {
        this.nickname = Stream(this.attrs.user.displayName());
      });

      extendMethod('flarum/common/components/EditUserModal', 'fields', function (items) {
        if (app.forum.attribute('displayNameDriver') !== 'nickname') return;

        if (!this.attrs.user.canEditNickname()) return;

        items.add(
          'nickname',
          <div className="Form-group">
            <label>{app.translator.trans('flarum-nicknames.forum.edit_user.nicknames_heading')}</label>
            <input
              className="FormControl"
              placeholder={extractText(app.translator.trans('flarum-nicknames.forum.edit_user.nicknames_text'))}
              bidi={this.nickname}
            />
          </div>,
          100
        );
      });

      extendMethod('flarum/common/components/EditUserModal', 'data', function (data) {
        if (app.forum.attribute('displayNameDriver') !== 'nickname') return;

        if (!this.attrs.user.canEditNickname()) return;

        if (this.nickname() !== this.attrs.user.displayName()) {
          data.nickname = this.nickname();
        }
      });

    },
  },
];
