// The poll editor.
//
// It is upstream `fof/polls`'s `CreatePollModal`: a question, a growing list
// of options, and the switches that decide whether a voter may pick one
// answer or several, and whether the tally is public.
//
// **THE OPTION ROWS ARE THE WHOLE FORM.** A poll with one option is a poll
// with no question, so the confirm control is refused until two answers have
// been typed AND the question has been. The same two limits are enforced
// server-side (`createPollHandler`), because a form that permits what the
// server refuses is a dead control.
//
// The poll is created against a POST: the post control opens this modal for a
// post the reader may edit, and the modal posts `data.relationships.post`.
import app from 'flarum/forum/app';
import FormModal from 'flarum/common/components/FormModal';
import Button from 'flarum/common/components/Button';
import { MIN_OPTIONS, answersFromPoll, pollAttributes } from '../utils/pollForm';

//
// **IT EXTENDS `FormModal`, NOT `Modal`.** Only `FormModal` wraps its content in
// a `<form>` and routes the submit event to `onsubmit`; a plain `Modal` renders
// the same markup with no form around it, so a `type="submit"` button does
// nothing and the handler never runs — a dialog that looks complete and saves
// nothing, with no error anywhere.
export default class CreatePollModal extends FormModal {
  oninit(vnode) {
    super.oninit(vnode);

    // TWO MODES, upstream's two modes. The post control opens the modal with
    // a POST and no `onsubmit`: the poll is created immediately against that
    // post. The composer opens it with neither and an `onsubmit`: the poll is
    // handed back and travels with the post the composer creates.
    this.post = this.attrs.post || null;

    this.saving = false;
    this.error = null;

    // The poll being EDITED, in composer mode. Upstream seeds the form from it
    // so "Edit poll" reopens what the reader already chose instead of a blank
    // form that would silently replace it.
    const existing = this.attrs.poll || {};

    // The answers are plain strings while the modal is open.
    this.question = existing.question || '';
    this.answers = answersFromPoll(existing, this.attrs.answers);

    this.allowMultipleVotes = !!existing.allowMultipleVotes;
    this.maxVotes = existing.maxVotes || 0;
    this.publicPoll = !!existing.publicPoll;
    this.hideVotes = !!existing.hideVotes;
  }

  className() {
    return 'CreatePollModal Modal--medium';
  }

  title() {
    return app.translator.trans('fof-polls.forum.modal.add_title');
  }

  content() {
    return (
      <div className="Modal-body">
        <div className="Form">
          <div className="Form-group">
            <label>{app.translator.trans('fof-polls.forum.modal.question_placeholder')}</label>
            <input
              className="FormControl CreatePollModal-question"
              value={this.question}
              placeholder={app.translator.trans('fof-polls.forum.modal.question_placeholder')}
              oninput={(event) => (this.question = event.target.value)}
            />
          </div>

          <div className="Form-group">
            <label>{app.translator.trans('fof-polls.forum.modal.options_label')}</label>

            {this.answers.map((answer, index) => (
              <div className="CreatePollModal-answer" key={index}>
                <input
                  className="FormControl"
                  value={answer}
                  placeholder={app.translator.trans('fof-polls.forum.modal.option_placeholder')}
                  // NO REDRAW IN THE HANDLER. A redraw mid-typing re-patches
                  // the form's inputs, and the element the reader is typing in
                  // can be re-bound to another field's handler — the answers
                  // then land in the wrong place and the form refuses a poll
                  // that was filled in completely. Nothing here is derived
                  // state, so there is nothing to re-render: the values are read
                  // when the poll is submitted.
                  oninput={(event) => (this.answers[index] = event.target.value)}
                />

                {this.answers.length > MIN_OPTIONS ? (
                  <Button
                    className="Button Button--icon"
                    icon="fas fa-times"
                    type="button"
                    onclick={() => {
                      this.answers.splice(index, 1);
                    }}
                  />
                ) : null}
              </div>
            ))}

            <Button className="Button Button--link" type="button" onclick={() => this.answers.push('')}>
              {app.translator.trans('fof-polls.forum.modal.add_option_label')}
            </Button>
          </div>

          <div className="Form-group">
            <label className="checkbox">
              <input
                type="checkbox"
                checked={this.allowMultipleVotes}
                onchange={(event) => (this.allowMultipleVotes = event.target.checked)}
              />{' '}
              {app.translator.trans('fof-polls.forum.modal.allow_multiple_votes_label')}
            </label>
          </div>

          {this.allowMultipleVotes ? (
            <div className="Form-group">
              <label>{app.translator.trans('fof-polls.forum.modal.max_votes_label')}</label>
              <input
                className="FormControl"
                type="number"
                min="0"
                value={this.maxVotes}
                oninput={(event) => (this.maxVotes = parseInt(event.target.value, 10) || 0)}
              />
              <div className="helpText">{app.translator.trans('fof-polls.forum.modal.max_votes_help')}</div>
            </div>
          ) : null}

          <div className="Form-group">
            <label className="checkbox">
              <input type="checkbox" checked={this.publicPoll} onchange={(event) => (this.publicPoll = event.target.checked)} />{' '}
              {app.translator.trans('fof-polls.forum.modal.public_poll_label')}
            </label>
          </div>

          <div className="Form-group">
            <label className="checkbox">
              <input type="checkbox" checked={this.hideVotes} onchange={(event) => (this.hideVotes = event.target.checked)} />{' '}
              {app.translator.trans('fof-polls.forum.modal.hide_votes_label')}
            </label>
          </div>

          {this.error ? <div className="Form-group"><div className="Alert Alert--error">{this.error}</div></div> : null}

          <div className="Form-group">
            <Button
              className="Button Button--primary"
              type="submit"
              loading={this.saving}
              onclick={(event) => {
                // **THE CLICK IS EXPLICIT.** A `type="submit"` button relies on
                // the modal's `<form>` reaching `onsubmit`, and when that wiring
                // is not what it looks like the browser submits the form
                // NATIVELY — the page navigates, the modal vanishes, and nothing
                // was saved, which reads as "it worked" and is not.
                event.preventDefault();
                this.submitPoll();
              }}
            >
              {app.translator.trans('fof-polls.forum.modal.submit')}
            </Button>
          </div>
        </div>
      </div>
    );
  }

  /**
   * Read the form's current values off the page.
   */
  readForm() {
    const modal = document.querySelector('.CreatePollModal');

    if (!modal) return;

    const question = modal.querySelector('.CreatePollModal-question');

    if (question) this.question = question.value;

    const answers = modal.querySelectorAll('.CreatePollModal-answer input');

    if (answers.length) this.answers = Array.from(answers).map((input) => input.value);
  }

  /**
   * Check the form against the two limits the SERVER enforces.
   *
   * It returns the message to show, or `null` when the form may be sent. The
   * same two limits are enforced by `createPollHandler` (a question, and at
   * least two distinct answers), so a form that permits what the server would
   * refuse cannot be reached from here.
   *
   * **IT VALIDATES ON SUBMIT RATHER THAN DISABLING THE BUTTON.** A `disabled`
   * attribute is derived state: it is only as fresh as the last redraw, and a
   * form whose button is still disabled after the reader has typed everything
   * is a form that looks broken. Upstream's dialog uses exactly these two
   * messages, and a message says WHY the form will not go.
   */
  validationError() {
    if (!this.question.trim()) {
      return app.translator.trans('fof-polls.forum.modal.include_question');
    }

    const answers = this.answers.map((answer) => answer.trim()).filter((answer) => answer !== '');
    const distinct = new Set(answers.map((answer) => answer.toLowerCase()));

    if (distinct.size < MIN_OPTIONS) {
      return app.translator.trans('fof-polls.forum.modal.min', { min: MIN_OPTIONS });
    }

    return null;
  }

  onsubmit(event) {
    event.preventDefault();
    this.submitPoll();
  }

  /**
   * Send the poll.
   *
   * It is called from the confirm button's own click AND from the form's
   * submit, so the dialog works whether or not the submit event reaches it —
   * and `saving` keeps the two paths from sending twice.
   */
  submitPoll() {
    if (this.saving) return;

    // **THE FORM IS READ FROM THE DOM.** The fields keep `this.question` and
    // `this.answers` in sync through their `oninput` handlers, but a controlled
    // input can lose a keystroke to a re-render — and the form must validate
    // what is ON SCREEN, not a parallel copy that may have drifted from it. A
    // dialog that refuses a poll the reader has filled in is indistinguishable
    // from one that is broken.
    this.readForm();

    const invalid = this.validationError();

    if (invalid) {
      this.error = invalid;
      m.redraw();
      return;
    }

    this.saving = true;
    this.error = null;
    m.redraw();

    const attributes = pollAttributes({
      question: this.question,
      answers: this.answers,
      allowMultipleVotes: this.allowMultipleVotes,
      maxVotes: this.maxVotes,
      publicPoll: this.publicPoll,
      hideVotes: this.hideVotes,
    });

    // **THE COMPOSER MODE SENDS NOTHING.** The poll travels with the post the
    // composer is about to create (`data.poll`), and the server stores it
    // inside that post's transaction. Posting it here would create a poll with
    // no post to hang it on.
    if (this.attrs.onsubmit) {
      this.attrs.onsubmit(attributes);
      app.modal.close();
      return;
    }

    app
      .request({
        method: 'POST',
        url: app.forum.attribute('apiUrl') + '/polls',
        body: {
          data: {
            type: 'polls',
            attributes,
            relationships: {
              post: { data: { type: 'posts', id: this.post.id() } },
            },
          },
        },
      })
      .then((payload) => {
        // The create response is the poll RESOURCE with its options: push it so
        // the poll and its answers are in the store.
        app.store.pushPayload(payload);

        // **THEN RE-READ THE POST.** The poll hangs off the post's `polls`
        // RELATIONSHIP, and the create response carries only the poll — so a
        // store with the poll and a post that does not name it renders
        // nothing, with a 201 on the wire and the modal closed. Splicing the
        // identifier into `rawRelationship('polls')` was the shortcut, and it
        // is a guess about the model's internals; the post's own read is the
        // authoritative answer, and it is the same refresh the like button
        // does for its count.
        return app
          .request({ url: app.forum.attribute('apiUrl') + '/posts/' + this.post.id() })
          .then((postPayload) => app.store.pushPayload(postPayload));
      })
      .then(() => {
        this.attrs.onsubmit && this.attrs.onsubmit();
        app.modal.close();
        m.redraw();
      })
      .catch((error) => {
        this.error = error && error.response && error.response.errors ? error.response.errors[0].detail : null;
        this.saving = false;
        m.redraw();
      });
  }
}
