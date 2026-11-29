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
        ? app.translator.trans('core.forum.discussion.viewing_one')
        : app.translator.trans('core.forum.discussion.viewing_count', { count: viewers.length });

    return (
      <div className="DiscussionHero-viewers" title={names.join(', ')}>
        <i className="fas fa-eye" aria-hidden="true" />
        <span className="DiscussionHero-viewers-count">{label}</span>
      </div>
    );
  }
}
