// The "Change nickname" dialog.
//
// It is upstream `flarum/nicknames`'s `js/src/forum/components/NicknameModal.js`:
// a small form with one field, and a save that PATCHes the account with
// `data.attributes.nickname`.
//
// **THE SAVE GOES THROUGH THE ACCOUNT'S OWN UPDATE**, because that is
// where upstream's nickname is written: `PATCH /api/users/{id}` with
// `data.attributes.nickname`, and no route of its own. The nickname is
// an ATTRIBUTE of the user resource, and the core's attribute writer
// applies it.
import app from 'flarum/forum/app';
import FormModal from 'flarum/common/components/FormModal';
import Button from 'flarum/common/components/Button';
import Stream from 'flarum/common/utils/Stream';
import Form from 'flarum/common/components/Form';

export default class NicknameModal extends FormModal {
  oninit(vnode) {
    super.oninit(vnode);

    // The field starts at the account's CURRENT name — the nickname
    // when the driver is on, the username when it is off — so the
    // dialog opens on what the reader sees today.
    this.nickname = Stream(app.session.user.displayName());
  }

  className() {
    return 'NicknameModal Modal--small';
  }

  title() {
    return app.translator.trans('flarum-nicknames.forum.change_nickname.title');
  }

  content() {
    return (
      <div className="Modal-body">
        <Form className="Form--centered">
          <div className="Form-group">
            <input type="text" autocomplete="off" name="nickname" className="FormControl" bidi={this.nickname} disabled={this.loading} />
          </div>
          <div className="Form-group Form-controls">
            <Button className="Button Button--primary Button--block" type="submit" loading={this.loading}>
              {app.translator.trans('flarum-nicknames.forum.change_nickname.submit_button')}
            </Button>
          </div>
        </Form>
      </div>
    );
  }

  onsubmit(e) {
    e.preventDefault();

    // An unchanged nickname is not a write: upstream's modal hides
    // itself, and a PATCH that changes nothing is a request the
    // server has no reason to accept.
    if (this.nickname() === app.session.user.displayName()) {
      this.hide();
      return;
    }

    this.loading = true;

    app.session.user
      .save(
        { nickname: this.nickname() },
        {
          errorHandler: this.onerror.bind(this),
        }
      )
      .then(this.hide.bind(this))
      .catch(() => {
        this.loading = false;
        m.redraw();
      });
  }
}
