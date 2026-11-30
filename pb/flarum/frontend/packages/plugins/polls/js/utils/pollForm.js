// The poll form's pure arithmetic.
//
// It is a module of its own so the two things the dialog must get right can be
// tested without a browser: the payload it hands back, and the way it seeds
// itself from a poll that already exists. The component keeps the rendering
// and the request.

/** The minimum number of options a poll needs. */
export const MIN_OPTIONS = 2;

/**
 * The answers to seed the form with.
 *
 * **TWO SPELLINGS, ONE READER.** Upstream's composer keeps a poll as
 * `options: [{answer}]`; this port's older create body used a flat `answers`
 * list. Both are accepted, and `fallback` covers the post control's own
 * `attrs.answers`. The result always has room for two rows, so the dialog
 * opens usable rather than refusing a poll the reader has not filled in yet.
 */
export function answersFromPoll(poll, fallback) {
  const source = poll || {};

  const answers = Array.isArray(source.options)
    ? source.options.map((option) => (typeof option === 'string' ? option : (option && option.answer) || ''))
    : Array.isArray(source.answers)
      ? source.answers
      : Array.isArray(fallback)
        ? fallback
        : [];

  const result = answers.slice();

  while (result.length < MIN_OPTIONS) result.push('');

  return result;
}

/**
 * The attributes the dialog hands back.
 *
 * **THE OPTIONS ARE UPSTREAM'S `[{answer}]`.** Its `CreatePollHandler` reads
 * `attributes.options[].answer`, and the create route accepts the flat
 * `answers` spelling too — but one shape is what the frontend SENDS, so the
 * server's shared parser is exercised the same way from both surfaces.
 *
 * `maxVotes` is zeroed when multiple votes are off: a cap on a single-choice
 * poll says nothing, and carrying a stale cap into the next poll the reader
 * creates is how a poll ends up allowing six votes on one answer.
 */
export function pollAttributes({ question, answers, allowMultipleVotes, maxVotes, publicPoll, hideVotes }) {
  return {
    question: String(question || '').trim(),
    options: (answers || [])
      .map((answer) => String(answer || '').trim())
      .filter((answer) => answer !== '')
      .map((answer) => ({ answer })),
    allowMultipleVotes: !!allowMultipleVotes,
    maxVotes: allowMultipleVotes ? maxVotes || 0 : 0,
    publicPoll: !!publicPoll,
    hideVotes: !!hideVotes,
  };
}
