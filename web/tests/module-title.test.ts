import { describe, expect, it } from "vitest";
import { composeModuleTitle, UMBRELLA_SEPARATOR } from "@/lib/module-title";

/**
 * The umbrella rule is shared with the Go side (`pb/umbrella`), so these pin the
 * exact strings both implementations must produce: a title composed on the
 * server and one composed in the SPA have to be indistinguishable.
 */
describe("composeModuleTitle", () => {
  it("leaves the title alone when no umbrella is set", () => {
    expect(composeModuleTitle("", "Memos", "Memos")).toBe("Memos");
    expect(composeModuleTitle(undefined, "Acme Memos", "Memos")).toBe("Acme Memos");
    expect(composeModuleTitle("   ", "Acme Memos", "Memos")).toBe("Acme Memos");
  });

  it("prefixes the module title with the umbrella", () => {
    expect(composeModuleTitle("Acme", "Memos", "Memos")).toBe(`Acme${UMBRELLA_SEPARATOR}Memos`);
    expect(composeModuleTitle("Acme", "Acme Memos", "Memos")).toBe("Acme::Acme Memos");
  });

  it("falls back to the module's own default when it has no name", () => {
    expect(composeModuleTitle("Acme", "", "Memos")).toBe("Acme::Memos");
    expect(composeModuleTitle("", "", "Memos")).toBe("Memos");
  });

  it("never prefixes twice", () => {
    // The wiki's branding form shows what the server serves, which is already
    // composed; a value coming back through it must not gain a second prefix.
    expect(composeModuleTitle("Acme", "Acme::Wiki", "Wiki")).toBe("Acme::Wiki");
  });

  it("trims both parts", () => {
    expect(composeModuleTitle("  Acme  ", "  Memos  ", "Memos")).toBe("Acme::Memos");
  });
});
