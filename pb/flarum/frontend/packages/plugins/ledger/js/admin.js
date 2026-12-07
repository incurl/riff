// The Points Ledger extension's admin initialiser.
//
// The nine settings here are the nine the SERVER READS
// (`plugins/ledger/redeem.go::PrivilegeCosts` and
// `plugins/ledger/rules.go::Decide`), and `settings_contract_test.go` fails
// the build if a declared setting has no reader. The reverse matters just as
// much: a setting the server reads and this page does not expose is a
// control an operator cannot reach.
//
// **EVERY KEY IS A COMPLETE LITERAL, NEVER ASSEMBLED FROM A PREFIX.** A key
// built as `'riff-ledger.cost_' + name` cannot be grepped for, and nothing
// can check its half — a typo in the suffix is invisible, the setting the
// operator saves is one the server never reads, and the form still looks
// right. `TestFrontend_TheAdminBundleRegistersEverySettingTheServerReads`
// greps this file for each key the Go side declares, which only works
// because they are literals.
//
// **THE LABELS ARE PLAIN STRINGS, NOT `trans()` CALLS.** The module emits an
// extension's `bundle.Locale` — its FORUM catalogue — for BOTH frontends, and
// the core's `admin-en.js` carries only `core.*`. So an extension's admin
// bundle receives no catalogue of its own and a `trans()` there renders the
// raw key. `clientTranslationKeys.test.js` cannot catch it either, because
// the key WOULD exist in the forum catalogue; the failure is that the ADMIN
// app never loads that file.
//
// The per-action rules (amounts, caps, cooldowns, excluded groups) are NOT
// here. They are rows in `ledger_point_rules`, edited through the plugin's
// own `/api/ledger/admin/rules` surface, because a rule is four numbers and a
// group list — a shape the settings registry cannot express, and half of it
// on a settings form would be worse than none.
import Extend from 'flarum/common/extenders';

const SECTION = 'points-ledger';

export const extend = [
  new Extend.Admin()
    .section(() => ({
      id: SECTION,
      icon: 'fas fa-coins',
      label: 'Points',
      description: 'Reward contribution with points, and let members spend them on privileges.',
    }))

    // The instance-wide switch. It is read BEFORE any individual rule, so
    // turning it off stops every automatic settlement at once.
    .setting(() => ({
      setting: 'riff-ledger.enabled',
      section: SECTION,
      type: 'bool',
      label: 'Award points for forum activity',
      help: 'Turning this off stops every automatic settlement at once, whatever the individual rules say. Members keep their points and the shop keeps working.',
      default: '1',
    }))

    // Pinning a discussion.
    .setting(() => ({
      setting: 'riff-ledger.cost_pin_discussion',
      section: SECTION,
      type: 'number',
      label: 'Cost in points: pinning a discussion',
      help: 'What a member pays to pin a discussion. A cost of zero takes the privilege out of the shop.',
      min: 0,
      default: 200,
    }))
    .setting(() => ({
      setting: 'riff-ledger.days_pin_discussion',
      section: SECTION,
      type: 'number',
      label: 'Days it lasts: pinning a discussion',
      help: 'How long a paid pin lasts. Zero means permanent.',
      min: 0,
      default: 7,
    }))

    // A custom title.
    .setting(() => ({
      setting: 'riff-ledger.cost_custom_title',
      section: SECTION,
      type: 'number',
      label: 'Cost in points: a custom title',
      help: 'What a member pays for a custom title. A cost of zero takes the privilege out of the shop.',
      min: 0,
      default: 500,
    }))
    .setting(() => ({
      setting: 'riff-ledger.days_custom_title',
      section: SECTION,
      type: 'number',
      label: 'Days it lasts: a custom title',
      help: 'How long a custom title lasts. Zero means permanent.',
      min: 0,
      default: 0,
    }))

    // The signature.
    .setting(() => ({
      setting: 'riff-ledger.cost_signature',
      section: SECTION,
      type: 'number',
      label: 'Cost in points: a signature',
      help: 'What a member pays to unlock a signature. A cost of zero takes the privilege out of the shop.',
      min: 0,
      default: 300,
    }))
    .setting(() => ({
      setting: 'riff-ledger.days_signature',
      section: SECTION,
      type: 'number',
      label: 'Days it lasts: a signature',
      help: 'How long a signature stays unlocked. Zero means permanent.',
      min: 0,
      default: 0,
    }))

    // The privileged group.
    .setting(() => ({
      setting: 'riff-ledger.cost_special_group',
      section: SECTION,
      type: 'number',
      label: 'Cost in points: the privileged group',
      help: 'What a member pays to join the privileged group. A cost of zero takes the privilege out of the shop.',
      min: 0,
      default: 1000,
    }))
    .setting(() => ({
      setting: 'riff-ledger.days_special_group',
      section: SECTION,
      type: 'number',
      label: 'Days it lasts: the privileged group',
      help: 'How long the group membership lasts. Zero means permanent.',
      min: 0,
      default: 30,
    })),
];
