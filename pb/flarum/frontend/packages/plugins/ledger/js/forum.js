// The Points Ledger extension's forum initialiser.
//
// Three things, and each is a place the port has shipped a half before:
//
//   the store types     `ledger-entries`, `ledger-freezes` and
//                       `ledger-privileges`, without which a response is
//                       DROPPED (the store refuses an unregistered type)
//   the model methods   `user.ledgerPoints()` and friends, without which
//                       the attribute exists in the payload and cannot be
//                       read
//   the page AND the    `/points` answers, and the sidebar offers it —
//   link to it          a route nothing points at is a page nobody uses
//
// NOTHING may touch `app.forum` or `app.session` at module scope: the
// shell runs `app.load(payload)`, then `app.bootExtensions(…)`, and only
// then `app.boot()` — and `app.boot()` is what assigns them.
import app from 'flarum/forum/app';
import Extend from 'flarum/common/extenders';
import { extend as extendMethod } from 'flarum/common/extend';
import User from 'flarum/common/models/User';
import LinkButton from 'flarum/common/components/LinkButton';

import { LedgerEntry, LedgerFreeze, LedgerPrivilege } from './models';
import PointsPage from './components/PointsPage';
import { addPointsInfo } from './addPointsInfo';

export const extend = [
  // The three types the ledger answers with. A type the store does not
  // know is a response thrown away with `Pushing object of type … not
  // allowed`, which renders the page empty and says nothing.
  new Extend.Store().add('ledger-entries', LedgerEntry).add('ledger-freezes', LedgerFreeze).add('ledger-privileges', LedgerPrivilege),

  new Extend.Routes().add('points', '/points', PointsPage),

  // The attributes the USER resource carries, as MODEL METHODS.
  //
  // The server sends them as plain attributes, and `user.ledgerPoints()`
  // is a method call: without the registration the method does not exist
  // on the model and the render throws — which `extend()` swallows, so
  // the badge simply never appears.
  new Extend.Model(User).attribute('ledgerPoints').attribute('ledgerLevel').attribute('ledgerLevelName').attribute('ledgerLevelColor'),

  {
    extend() {
      // The LINK to the page.
      //
      // It goes in the index sidebar's `navItems`, where the forum's own
      // navigation lives. The component is named by PATH because the
      // sidebar is a LAZY CHUNK: a static import would resolve to
      // `undefined` at bundle-evaluation time and the `extend` call would
      // throw.
      //
      // It is offered only to a signed-in reader, because every route
      // behind the page answers 401 for a guest — a link that leads to a
      // refusal is an affordance nobody can use.
      extendMethod('flarum/forum/components/IndexSidebar', 'navItems', function (items) {
        if (!app.session.user) return;

        items.add(
          'points',
          <LinkButton href={app.route('points')} icon="fas fa-coins">
            {app.translator.trans('flarum-ledger.forum.nav_link')}
          </LinkButton>,
          60
        );
      });

      addPointsInfo();
    },
  },
];
