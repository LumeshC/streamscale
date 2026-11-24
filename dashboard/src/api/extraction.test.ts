import { request, UNAUTHORIZED_EVENT } from "./client";
import { api } from "./extraction";
import { mockApi } from "../test-utils";

afterEach(() => {
  vi.unstubAllGlobals();
  document.cookie = "ss_csrf=; expires=Thu, 01 Jan 1970 00:00:00 GMT";
});

describe("request (mutations)", () => {
  it("sends the CSRF token from the ss_csrf cookie on state-changing requests only", async () => {
    document.cookie = "ss_csrf=tok-123";
    const { calls } = mockApi(() => ({ status: 202, body: { job_id: "j1" } }));
    await api.submit({ urls: ["https://example.com/"], profile: "auto", render: "auto", options: { ocr: false } });
    await api.listJobs({});
    expect(calls[0].method).toBe("POST");
    expect(calls[0].headers["X-CSRF-Token"]).toBe("tok-123");
    expect(calls[0].body).toEqual({ urls: ["https://example.com/"], profile: "auto", render: "auto", options: { ocr: false } });
    expect(calls[1].headers["X-CSRF-Token"]).toBeUndefined();
  });

  it("returns undefined for 204 and announces 401s", async () => {
    mockApi((c) => (c.path === "/v1/auth/logout" ? { status: 204 } : { status: 401, body: { error: { code: "unauthorized", message: "no" } } }));
    await expect(api.logout()).resolves.toBeUndefined();
    const heard = vi.fn();
    window.addEventListener(UNAUTHORIZED_EVENT, heard);
    await expect(request("/v1/extractions")).rejects.toMatchObject({ status: 401, code: "unauthorized" });
    expect(heard).toHaveBeenCalledTimes(1);
    window.removeEventListener(UNAUTHORIZED_EVENT, heard);
  });

  it("builds download links under /api", () => {
    expect(api.exportHref("j1", "csv")).toBe("/api/v1/extractions/j1/download?format=csv");
  });
});
