// The Nicknames extension's admin initialiser.
//
// It is upstream `flarum/nicknames`'s `js/src/admin/extend.tsx`: the
// operator's validation rules, the permission that lets an account change
// its own nickname, and the warning that says the extension does nothing
// until the display-name driver is switched.
//
// **THE LABELS ARE PLAIN STRINGS, NOT `trans()` CALLS.** The shell loads an
// extension's catalogue for the FORUM app only (`Module.scriptURLs` emits
// `bundle.Locale`, which is `forum-en.js`, for both frontends) and the core's
// `admin-en.js` carries only `core.*` keys — so a `trans()` call in an admin
// bundle renders its raw key. That is why the tags and sitemap extensions have
// no `trans()` in their admin bundles either.
//
// **THE WRONG-DRIVER WARNING IS THE POINT OF THE PAGE.** The nickname is only
// a thing when the operator has chosen the nickname display-name driver on the
// Basics page; with the driver off, every setting here configures nothing a
// reader can see. Upstream warns in the same place, and the warning links to
// the Basics page.
import Extend from 'flarum/common/extenders';
import app from 'flarum/admin/app';
import Alert from 'flarum/common/components/Alert';
import Link from 'flarum/common/components/Link';

export const extend = [
  new Extend.Admin()
    // The warning: the driver is not the nickname one, so nothing on this
    // page is in force.
    .customSetting(function () {
      if (app.data.settings.display_name_driver === 'nickname') return;

      return (
        <div className="Form-group">
          <Alert dismissible={false}>
            You must select "nickname" as the display name driver on the{' '}
            <Link href={app.route('basics')}>Basics Page</Link> for this extension to take effect.
          </Alert>
        </div>
      );
    })
    .section(
      () => ({
        id: 'validation',
        icon: 'fas fa-check-double',
        label: 'Validation',
        description: 'Rules every nickname has to follow.',
      }),
      10
    )
    .setting(() => ({
      setting: 'flarum-nicknames.unique',
      section: 'validation',
      type: 'boolean',
      label: 'Require unique nicknames',
    }))
    .setting(() => ({
      setting: 'flarum-nicknames.regex',
      section: 'validation',
      type: 'text',
      label: 'Regular expression for validation',
    }))
    .setting(() => ({
      setting: 'flarum-nicknames.min',
      section: 'validation',
      type: 'number',
      label: 'Minimum nickname length',
    }))
    .setting(() => ({
      setting: 'flarum-nicknames.max',
      section: 'validation',
      type: 'number',
      label: 'Maximum nickname length',
    }))
    .permission(
      () => ({
        icon: 'fas fa-user-tag',
        label: 'Edit own nickname',
        permission: 'user.editOwnNickname',
      }),
      'start'
    ),
];
