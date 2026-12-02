// The hero of a tag's page.
//
// The core's `Hero` renders its contents with `this.bodyItems().toArray()`,
// so `bodyItems()` must return an ITEM LIST. A plain ARRAY has no
// `toArray` method: the hero render throws, and the page comes up with
// no title, no description and no count — with a clean console, because
// the throw is inside Mithril's render.
const fs = require('fs');
const path = require('path');

// The extension's own source tree — this file sits in it.
const PLUGIN = __dirname;

describe("the tag hero", () => {
  it("returns its contents as an ItemList", () => {
    const source = fs.readFileSync(path.join(PLUGIN, "TagHero.js"), "utf8");

    // The contract, from the core:
    //   abstract bodyItems(): ItemList<Mithril.Children>;
    expect(source).toMatch(/new ItemList\(\)/);
    expect(source).toMatch(/items\.add\(/);
  });

  it("does not return a bare array", () => {
    const source = fs.readFileSync(path.join(PLUGIN, "TagHero.js"), "utf8");

    // The shape that broke it: a returned array literal.
    expect(source).not.toMatch(/bodyItems\(\)\s*\{\s*const tag = this\.attrs\.model;\s*return \[/);
  });
});
