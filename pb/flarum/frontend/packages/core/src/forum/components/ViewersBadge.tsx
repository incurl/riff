import app from '../../forum/app';
import Component from '../../common/Component';
import { discussionChannel } from '../utils/realtimeClient';

import type Discussion from '../../common/models/Discussion';
import type Mithril from 'mithril';

export interface IViewersBadgeAttrs {
  discussion: Discussion;
}

/**
 * How many other readers are on this discussion, live.
 *
 * The count comes from the realtime presence channel the discussion page
 * subscribes to (`join`/`leave` pushes), so it costs no request: there is
 * nothing to poll and nothing to fetch. The list is rendered as a title so the
 * names are one hover away without a second component; a guest is counted but
 * not named, because a guest has no username.
 *
 * **THE TRANSLATION KEY IS `core.forum.viewers_badge.*`, NOT UPSTREAM'S
 * `core.views.discussion.viewing_*`.** Upstream renders the discussion hero
 * on the SERVER, so its live-viewing strings live in the `views` namespace —
 * which never reaches the browser. This badge is a CLIENT component (it reads
 * the realtime presence channel), so it asks the translator, and the
 * translator only holds the keys the client bundle carries: the compiler's
 * frontend filter keeps `*.forum.*` and `*.lib.*` and drops `core.views.*`
 * from BOTH bundles. Asking for a `views` key renders the raw key; asking
 * for `core.forum.discussion.viewing_count` renders the raw key too, because
 * that spelling does not exist in the catalogue at all. The strings are
 * therefore declared in a client namespace, under a riff-specific key.
 */
export default class ViewersBadge extends Component<IViewersBadgeAttrs> {
  view(): Mithril.Children {
    const id = this.attrs.discussion.id();
    if (!id) return null;

    const viewers = app.realtime.viewers(discussionChannel(id));
    if (viewers.length === 0) return null;

    const names = viewers.map((viewer) => viewer.username).filter((name) => name !== '');

    const label =
      viewers.length === 1
        ? app.translator.trans('core.forum.viewers_badge.viewing_one')
        : app.translator.trans('core.forum.viewers_badge.viewing_count', { count: viewers.length });

    return (
      <div className="DiscussionHero-viewers" title={names.join(', ')}>
        <i className="fas fa-eye" aria-hidden="true" />
        <span className="DiscussionHero-viewers-count">{label}</span>
      </div>
    );
  }
}
