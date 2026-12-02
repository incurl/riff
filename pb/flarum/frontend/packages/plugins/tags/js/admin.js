// The Tags extension's admin initialiser.
//
// Upstream's `flarum/tags` uses a CUSTOM PAGE — the tag TREE (primary
// and secondary, with create buttons and drag-to-reorder) on one tab,
// and the count settings on another. It is registered with
// `Extend.Admin().page(TagsPage)`, and the admin application renders a
// custom page INSTEAD of the plain settings list.
//
// The store needs to know the `tags` type here too: the page pushes the
// tag list into the store, and `pushObject` throws "Pushing object of
// type `tags` not allowed" for a type that is not registered as a
// model.
//
// The label and the help text are plain strings rather than
// `app.translator.trans(...)` calls: this port vendors no upstream
// extension locale files, so a translation key would render as the
// key itself.
import app from 'flarum/admin/app';
import Extend from 'flarum/common/extenders';
import { Tag } from './models';
import TagsPage from './admin/TagsPage';
import addTagsPermissionScope from './admin/addTagsPermissionScope';
import addTagsHomePageOption from './admin/addTagsHomePageOption';
import TagListState from './states/TagListState';

export const extend = [
  // The permission scope: a RESTRICTED tag gets its own column in the
  // admin permission grid, so a permission can be granted for that tag
  // alone. The Go layer enforces the scope; without this the grid could
  // not GRANT one.
  addTagsPermissionScope(),

  // **THE "TAGS" HOME-PAGE OPTION.** The administrator picks the forum's
  // front page, and upstream offers the taxonomy as one of the choices.
  // It is a SEPARATE extension from the tag page itself — upstream's
  // `addTagsHomePageOption` — because the option belongs to the Basics
  // page, which the core owns.
  addTagsHomePageOption(),

  // The store needs to know the `tags` type, or the page's tag list is
  // refused.
  new Extend.Store().add('tags', Tag),

  new Extend.Admin().page(TagsPage),

  {
    extend() {
      // **THE ADMIN APPLICATION HAS ITS OWN TAG LIST.** Upstream sets
      // `app.tagList = new TagListState()` in the admin initialiser too,
      // because the admin application is a different application with its
      // own `window.app` — and the two states must not share a request
      // cache across two applications.
      app.tagList = new TagListState();
    },
  },
];
