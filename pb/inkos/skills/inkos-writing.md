---
name: inkos-writing
description: Write a chapter of a book with InkOS, or change its world state, through the module's own tools.
---

# Writing with InkOS

This skill is the module's own; it describes how to work with the tools this
instance exposes. It is not one of upstream InkOS's method documents.

## The two kinds of change

There are two, and confusing them is the failure this skill exists to prevent.

**Prose** comes from writing a chapter. That runs the whole pipeline — plan,
compose, draft, settle, audit, revise — and it is the only way a chapter text is
produced. It is queued, so the call returns before the chapter exists.

**World state** comes from a patch. Facts, hooks and the chapter summary change only
through `inkos_apply_delta`, which the core validates before applying. There is no
tool that writes a snapshot, and there is no prose you can write that changes the
truth: state follows the chapter, never the other way round.

## The order that works

1. `inkos_list_books`, then `inkos_get_book` — find the book and read
   `last_applied_chapter`.
2. `inkos_read_state` — read the facts and the open hooks. This is the truth the
   pipeline itself reasons from, so reading it is how you know what the next chapter
   owes the reader.
3. `inkos_write_chapter` for `last_applied_chapter + 1`. The chapter must be exactly
   one past the last settled one; anything else is refused before a model is called,
   because a skipped projection loses the facts of the chapters in between.
4. Poll `inkos_get_book` until `last_applied_chapter` advances. Watch
   `inkos_read_state`'s SSE stream if you want progress.
5. Read the new chapter and its observations before writing the next one.

## When the audit disagrees

An audit that blocks has already caused a rewrite inside the pipeline. If a chapter
still reads wrong, `inkos_rollback_chapter` restores the truth from the snapshot taken
before the run — then the chapter can be written again with a clearer brief. Rolling
back is the recovery path; a retry alone will refuse, because the chapter is already
settled.

## What to say to the author

Report what changed, not what you intended. A chapter is proved by
`last_applied_chapter` advancing, never by your own account of the work.
