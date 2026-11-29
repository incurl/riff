/**
 * The instance's UMBRELLA rule for module titles.
 *
 * One riff host serves several modules — the memos SPA, the forum and the wiki —
 * and each has its own name. An administrator can set an umbrella name in
 * System → Basic; when it is set, every module title reads
 * `{umbrella}::{module title}`, so several modules on one host read as one
 * product in a browser tab.
 *
 * The rule is deliberately identical to the Go side (`pb/umbrella`): trim both
 * parts, fall back to the module's own default when it has no name of its own,
 * and never prefix a title that already carries the umbrella — a value that came
 * back through a form must not gain a second prefix per visit.
 */

/** The separator between the umbrella and the module's own title. */
export const UMBRELLA_SEPARATOR = "::";

/**
 * Compose one module title.
 *
 * @param umbrella the configured umbrella, `undefined`/`""` for "none"
 * @param title the module's own name, `undefined`/`""` for "unset"
 * @param fallback what the module is called when its own name is unset
 */
export function composeModuleTitle(umbrella: string | undefined | null, title: string | undefined | null, fallback: string): string {
  const name = (umbrella ?? "").trim();
  const own = (title ?? "").trim() || fallback;

  if (name === "") return own;
  if (own.startsWith(`${name}${UMBRELLA_SEPARATOR}`)) return own;

  return `${name}${UMBRELLA_SEPARATOR}${own}`;
}
