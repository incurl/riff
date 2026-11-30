import { MIN_OPTIONS, answersFromPoll, pollAttributes } from './pollForm';

// The poll form's two pieces of arithmetic, tested without a browser.
//
// The composer's path is only as good as the payload it hands the server: a
// wrong shape here is a 422 the reader sees as "the poll could not be read",
// with the form filled in correctly.

describe('the poll form', () => {
  it("seeds itself from upstream's option objects", () => {
    const answers = answersFromPoll({
      question: 'Which?',
      options: [{ answer: 'First' }, { answer: 'Second' }, { answer: 'Third' }],
    });

    expect(answers).toEqual(['First', 'Second', 'Third']);
  });

  it('seeds itself from the flat answers spelling', () => {
    expect(answersFromPoll({ answers: ['A', 'B'] })).toEqual(['A', 'B']);
  });

  it('always opens with two rows, even with no poll', () => {
    const answers = answersFromPoll(null);

    expect(answers).toHaveLength(MIN_OPTIONS);
    expect(answers).toEqual(['', '']);

    expect(answersFromPoll({ options: [{ answer: 'Only one' }] })).toHaveLength(MIN_OPTIONS);
  });

  it("hands back upstream's option objects", () => {
    const attributes = pollAttributes({
      question: '  Which one?  ',
      answers: [' First ', '', 'Second'],
      allowMultipleVotes: false,
      maxVotes: 3,
      publicPoll: true,
      hideVotes: false,
    });

    expect(attributes).toEqual({
      question: 'Which one?',
      options: [{ answer: 'First' }, { answer: 'Second' }],
      allowMultipleVotes: false,
      maxVotes: 0,
      publicPoll: true,
      hideVotes: false,
    });
  });

  it('keeps a multiple-vote cap only when multiple votes are allowed', () => {
    expect(
      pollAttributes({ question: 'Q', answers: ['A', 'B'], allowMultipleVotes: true, maxVotes: 2 }).maxVotes
    ).toBe(2);
  });
});
