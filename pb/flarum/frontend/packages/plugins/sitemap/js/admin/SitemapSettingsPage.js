// The Sitemap extension's admin page.
//
// It mirrors upstream `fof/sitemap`'s `SitemapSettingsPage`: the generation mode
// and its rebuild control first, the two content exclusions next, then the
// "soft 404" thresholds and the advanced switches.
//
// Every setting key here is the SERVER's key (`pb/flarum/plugins/sitemap/
// settings.go`), and the same string is declared in the Go settings schema. The
// settings contract test reads this file and fails if a form field names a
// setting nothing reads — a control that changes nothing is worse than an absent
// one.
import app from 'flarum/admin/app';
import ExtensionPage from 'flarum/admin/components/ExtensionPage';
import Button from 'flarum/common/components/Button';
import ItemList from 'flarum/common/utils/ItemList';

/** The settings, as the page refers to them. */
const MODE = 'fof-sitemap.mode';
const FREQUENCY = 'fof-sitemap.frequency';
const EXCLUDE_USERS = 'fof-sitemap.excludeUsers';
const EXCLUDE_TAGS = 'fof-sitemap.excludeTags';
const USER_THRESHOLD = 'fof-sitemap.model.user.comments.minimum_item_threshold';
const TAG_THRESHOLD = 'fof-sitemap.model.tags.discussion.minimum_item_threshold';
const INCLUDE_PRIORITY = 'fof-sitemap.include_priority';
const INCLUDE_CHANGEFREQ = 'fof-sitemap.include_changefreq';

export default class SitemapSettingsPage extends ExtensionPage {
  oninit(vnode) {
    super.oninit(vnode);

    this.loading = false;
  }

  /**
   * Whether a build is cached, which is the only case where the rebuild button
   * means anything: in runtime mode every request builds its own document.
   *
   * It reads the LIVE setting stream, not the forum attribute, so flipping the
   * select to "cached" shows the button before the form is saved — the attribute
   * is the stored value and would lag by one save.
   */
  isCachedMode() {
    return this.setting(MODE)() !== 'run';
  }

  /** When the cached document was last built, as the admin payload carries it. */
  lastBuildTime() {
    const stored = app.data.settings['fof-sitemap.last_build_time'];

    if (!stored) return null;

    const stamp = parseInt(stored, 10);

    if (isNaN(stamp)) return null;

    return new Date(stamp * 1000).toLocaleString();
  }

  /** Rebuilds the cached sitemap through the plugin's own route. */
  buildSitemap() {
    this.loading = true;
    m.redraw();

    app
      .request({
        method: 'DELETE',
        url: app.forum.attribute('apiUrl') + '/fof-sitemap/build',
      })
      .then(() => app.alerts.show({ type: 'success' }, 'The sitemap has been rebuilt.'))
      .catch(() => app.alerts.show({ type: 'error' }, 'The sitemap could not be rebuilt.'))
      .finally(() => {
        this.loading = false;
        m.redraw();
      });
  }

  content() {
    return (
      <div className="ExtensionPage-settings FoFSitemapSettingsPage">
        <div className="container">{this.sections().toArray()}</div>
      </div>
    );
  }

  sections() {
    const items = new ItemList();

    items.add('mode', this.modeSection(), 100);
    items.add('exclusions', this.exclusionSection(), 80);
    items.add('advanced', this.advancedSection(), 60);
    items.add('submit', this.submitButton(), 10);

    return items;
  }

  modeSection() {
    const lastBuild = this.lastBuildTime();

    return (
      <div className="Form-group">
        {this.buildSettingComponent({
          type: 'select',
          setting: MODE,
          options: {
            run: 'Runtime - build on each request',
            'multi-file': 'Cached - build ahead of requests',
          },
          label: 'Generation mode',
        })}

        <p className="helpText">
          Runtime mode generates the sitemap whenever a crawler asks for it: always current, and the whole forum is walked
          once per request.
        </p>
        <p className="helpText">
          Cached mode builds the document ahead of time, and rebuilds it on the schedule below or on demand. A large forum
          should use it.
        </p>

        {this.isCachedMode() && (
          <div className="Form-group">
            {lastBuild && (
              <p className="helpText">
                <strong>Last built:</strong> {lastBuild}
              </p>
            )}

            <Button className="Button Button--primary" loading={this.loading} disabled={this.loading} onclick={() => this.buildSitemap()}>
              Rebuild sitemap
            </Button>

            <p className="helpText">Rebuilds the cached sitemap immediately, without waiting for the schedule.</p>
          </div>
        )}
      </div>
    );
  }

  exclusionSection() {
    return (
      <div className="Form-group">
        <h3>Content</h3>

        {this.buildSettingComponent({
          type: 'bool',
          setting: EXCLUDE_USERS,
          label: 'Exclude user profiles',
          help: 'Leaves the profile pages out of the sitemap, and disallows them in robots.txt.',
        })}

        {this.buildSettingComponent({
          type: 'bool',
          setting: EXCLUDE_TAGS,
          label: 'Exclude tag pages',
          help: 'Leaves the tag pages out of the sitemap, and disallows them in robots.txt.',
        })}

        {this.buildSettingComponent({
          type: 'number',
          setting: USER_THRESHOLD,
          min: 0,
          required: true,
          label: 'Minimum comments before a profile is listed',
          help: 'A profile with fewer comments is an empty page to a crawler, which is what this guard is for.',
        })}

        {this.buildSettingComponent({
          type: 'number',
          setting: TAG_THRESHOLD,
          min: 0,
          required: true,
          label: 'Minimum discussions before a tag is listed',
          help: 'A tag with fewer discussions is an empty page to a crawler, which is what this guard is for.',
        })}
      </div>
    );
  }

  advancedSection() {
    return (
      <div className="Form-group">
        <h3>Advanced</h3>

        {this.buildSettingComponent({
          type: 'select',
          setting: FREQUENCY,
          options: {
            hourly: 'Hourly',
            'twice-daily': 'Twice a day',
            daily: 'Daily',
          },
          label: 'Cached rebuild frequency',
        })}

        {this.buildSettingComponent({
          type: 'bool',
          setting: INCLUDE_PRIORITY,
          label: 'Include <priority> in the sitemap',
          help: 'Off by default: search engines ignore it, and a wrong value is worse than none.',
        })}

        {this.buildSettingComponent({
          type: 'bool',
          setting: INCLUDE_CHANGEFREQ,
          label: 'Include <changefreq> in the sitemap',
          help: 'Off by default: search engines ignore it, and a wrong value is worse than none.',
        })}
      </div>
    );
  }
}
