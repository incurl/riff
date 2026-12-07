// A member's points and level, beside their name.
//
// The server publishes `ledgerPoints`, `ledgerLevel`, `ledgerLevelName`
// and `ledgerLevelColor` on the USER resource, and NOTHING rendered them
// — an attribute that travels to the browser and is never read is a
// column of the payload that costs a query per row on the server for no
// visible effect. This puts them where a reader looks: the post's author
// line and the user card.
//
// **THE BADGE IS GATED ON THE ATTRIBUTE'S PRESENCE, NOT ON A FLAG.**
// `ledgerPoints()` is a method call, and it exists only where the server
// sent the attribute; where it did not, the accessor returns undefined
// and this renders nothing. That is the right test: a forum whose ledger
// is switched off publishes nothing, and the badge simply does not
// appear — no setting to keep in step, and no possibility of the two
// disagreeing.
//
// The ITEM LISTS are what both components already offer, so the badge is
// added without reaching into another component's markup (which is what
// upstream's DOM surgery does).
import app from 'flarum/forum/app';
import { extend } from 'flarum/common/extend';
import PostUser from 'flarum/forum/components/PostUser';
import UserCard from 'flarum/forum/components/UserCard';

import { formatPoints } from './utils/points';

/** The level pill: the level's name, in the operator's colour. */
function levelBadge(user) {
  if (typeof user.ledgerLevelName !== 'function') return null;

  const name = user.ledgerLevelName();
  if (!name) return null;

  const color = typeof user.ledgerLevelColor === 'function' ? user.ledgerLevelColor() : '';

  return (
    <span className="Points-badge" style={color ? { color } : undefined} title={name}>
      {name}
    </span>
  );
}

/** The points pill, or null when the server published no balance. */
function pointsBadge(user) {
  if (typeof user.ledgerPoints !== 'function') return null;

  const points = user.ledgerPoints();
  if (points === undefined || points === null) return null;

  return (
    <span className="Points-badge Points-badge--points">
      <i className="fas fa-coins" aria-hidden="true" /> {formatPoints(points)}
    </span>
  );
}

export function addPointsInfo() {
  // The author line under a post.
  extend(PostUser.prototype, 'userViewItems', function (items, user) {
    if (!user) return items;

    const badges = [pointsBadge(user), levelBadge(user)].filter(Boolean);
    if (badges.length === 0) return items;

    items.add('ledger', <span className="Post-Ledger">{badges}</span>, 88);

    return items;
  });

  // The user card, in the info list beside the joined date.
  extend(UserCard.prototype, 'infoItems', function (items) {
    const user = this.attrs.user;
    if (!user) return items;

    const points = pointsBadge(user);
    if (!points) return items;

    items.add('ledger', <span className="UserCard-ledger">{points}</span>, 51);

    return items;
  });

  // And on the profile hero, where the level says the most.
  extend(UserCard.prototype, 'contentItems', function (items) {
    const user = this.attrs.user;
    if (!user) return items;

    const level = levelBadge(user);
    if (!level) return items;

    items.add('ledger-level', <div className="UserCard-ledger-level">{level}</div>, 86);

    return items;
  });
}
