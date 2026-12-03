import { describe, expect, it } from "vitest";
import { classifyNavigation, isReload } from "./externalLinks";

const APP = "http://localhost:17373";

describe("classifyNavigation", () => {
  it("keeps the app's own origin in the window", () => {
    expect(classifyNavigation("http://localhost:17373/conversation.html?s=1", APP)).toBe("allow");
  });

  it("sends other http(s) origins to the browser, other localhost ports included", () => {
    expect(classifyNavigation("https://example.com/docs", APP)).toBe("external");
    expect(classifyNavigation("http://localhost:3000/", APP)).toBe("external");
  });

  it("drops everything that isn't http(s)", () => {
    expect(classifyNavigation("mailto:a@b.c", APP)).toBe("block");
    expect(classifyNavigation("file:///etc/hosts", APP)).toBe("block");
    expect(classifyNavigation("javascript:alert(1)", APP)).toBe("block");
    expect(classifyNavigation("not a url", APP)).toBe("block");
  });
});

describe("isReload", () => {
  it("lets the page reload itself: the target is the window's current same-origin URL", () => {
    expect(isReload("http://localhost:17373/", "http://localhost:17373/", APP)).toBe(true);
    expect(isReload("http://localhost:17373/a.html?s=1", "http://localhost:17373/a.html?s=1", APP)).toBe(true);
  });

  it("does not let a move to another page of the app through", () => {
    expect(isReload("http://localhost:17373/b.html", "http://localhost:17373/a.html", APP)).toBe(false);
    expect(isReload("http://localhost:17373/a.html?x=1", "http://localhost:17373/a.html", APP)).toBe(false);
  });

  it("never lets an off-origin page through, even when it is the current one", () => {
    expect(isReload("https://example.com/", "https://example.com/", APP)).toBe(false);
    expect(isReload("http://localhost:3000/", "http://localhost:3000/", APP)).toBe(false);
  });

  it("needs a current URL and ignores non-http targets", () => {
    expect(isReload("http://localhost:17373/", "", APP)).toBe(false);
    expect(isReload("file:///etc/hosts", "file:///etc/hosts", APP)).toBe(false);
    expect(isReload("not a url", "not a url", APP)).toBe(false);
  });
});
