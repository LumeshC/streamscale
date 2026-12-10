import { MAX_URLS, parseUrlList, urlProblem } from "./urls";

describe("urlProblem (mirrors the API's URL policy)", () => {
  it.each([
    ["https://example.com/a?q=1", null],
    ["http://8.8.8.8/", null],
    ["https://example.com:443/x", null],
    ["ftp://example.com/", "only http and https"],
    ["https://user:pw@example.com/", "credentials"],
    ["https://example.com:8080/", "ports"],
    ["http://127.0.0.1/", "private"],
    ["http://10.1.2.3/", "private"],
    ["http://169.254.169.254/latest/meta-data", "private"],
    ["http://[::1]/", "private or loopback"],
    ["http://0x7f000001/", "loopback"],
    ["http://localhost/", "internal hostnames"],
    ["http://postgres:5432/", "ports"],
    ["http://metadata.google.internal/", "internal hostnames"],
    ["example.com", "not a valid URL"],
  ])("%s", (url, expected) => {
    const p = urlProblem(url);
    if (expected === null) expect(p).toBeNull();
    else expect(p).toContain(expected);
  });
});

describe("parseUrlList", () => {
  it("ignores blank lines, reports per-line problems and duplicates", () => {
    const r = parseUrlList("https://a.example/x\n\n  ftp://b.example/\nhttps://a.example/x#frag\n");
    expect(r.urls).toHaveLength(3);
    expect(r.problems).toEqual([
      { index: 1, reason: "only http and https URLs are allowed" },
      { index: 2, reason: "duplicate of line 1" },
    ]);
  });
  it("caps the batch size", () => {
    const text = Array.from({ length: MAX_URLS + 1 }, (_, i) => `https://e.example/${i}`).join("\n");
    expect(parseUrlList(text).problems.at(-1)?.reason).toContain(`at most ${MAX_URLS}`);
  });
});
