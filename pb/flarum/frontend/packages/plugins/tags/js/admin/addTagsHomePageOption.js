// The "Tags" home-page option.
//
// It is upstream `flarum/tags`'s `js/src/admin/addTagsHomePageOption.js`:
// the administrator picks the forum's front page on the Basics page, and
// upstream offers the taxonomy as one of the choices.
//
// **THE PATH IS THE ROUTE'S, AND THE ROUTE IS THE PORT'S OWN.** The
// Basics page stores the chosen path in the `default_route` setting and
// the forum document publishes it as `defaultRoute`; the application
// then moves that route to `/` (see `ForumApplication::mount`). So the
// option's path has to be the route's path exactly — `/tags` — or the
// setting names a route that does not exist and the forum falls back to
// the index page.
//
// **THE LABEL IS A PLAIN STRING**, not a `trans()` call. Upstream asks
// for `flarum-tags.admin.basics.tags_label`, and the language packs carry
// that key — but the CORE's English catalogue does not, because this port
// vendors no upstream extension locale files. A `trans()` call would
// therefore render the raw key in English, which is the defect the
// catalogue rule exists to prevent. The plain string is what every other
// admin extension here does.
//
// **UPSTREAM'S FILE REFERENCES `app` WITHOUT IMPORTING IT.** It is
// upstream's own code, and it works there only because the admin bundle
// runs with `app` as a global. Here `app` is a module-scoped import, so
// the import is what makes the label resolve.
import { extend } from 'flarum/common/extend';
import BasicsPage from 'flarum/admin/components/BasicsPage';

export default function addTagsHomePageOption() {
  return { extend: registerHomePageOption };
}

/**
 * Add the option to the Basics page.
 *
 * It is an extender rather than a side effect, because the bundle's
 * `extend` array is a list of EXTENDERS: an entry that is not one is a
 * hole in the array, and `bootExtensions` walks it calling `extend` on
 * every entry — so a hole throws and takes the whole admin boot with it.
 */
function registerHomePageOption() {
  extend(BasicsPage, 'homePageItems', (items) => {
    items.add('tags', {
      path: '/tags',
      label: 'Tags',
    });
  });
}
