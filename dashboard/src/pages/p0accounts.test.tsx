// P0-1: sign-up, address confirmation, password reset and change in the dashboard.
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import App from "../App";
import { type ApiCall, mockApi } from "../test-utils";

const ME = { principal: "user:u1", user_id: "u1", email: "ada@example.com", role: "user", via: "session" };
const UNAUTH = { status: 401, body: { error: { code: "unauthorized", message: "x" } } };
const OPEN = { body: { signup: true, password_reset: true } };
const CLOSED = { body: { signup: false, password_reset: false } };
const GOOD = "correct horse battery";

function renderAt(path: string) {
  window.history.pushState(null, "", path);
  return render(<App />);
}

afterEach(() => vi.unstubAllGlobals());

describe("sign-in page links", () => {
  it("offers sign-up and reset when the server can send email", async () => {
    mockApi((c) => (c.path === "/v1/auth/me" ? UNAUTH : c.path === "/v1/auth/options" ? OPEN : undefined));
    renderAt("/");
    expect(await screen.findByRole("link", { name: "Create an account" })).toHaveAttribute("href", "/signup");
    expect(screen.getByRole("link", { name: "Forgot your password?" })).toHaveAttribute("href", "/forgot");
  });

  it("hides them when it can't", async () => {
    const { calls } = mockApi((c) => (c.path === "/v1/auth/me" ? UNAUTH : c.path === "/v1/auth/options" ? CLOSED : undefined));
    renderAt("/");
    await waitFor(() => expect(calls.some((c) => c.path === "/v1/auth/options")).toBe(true));
    expect(await screen.findByText(/Ask an administrator if you need one/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Create an account" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Forgot your password?" })).toBeNull();
  });

  it("offers a new link when the address is not confirmed yet", async () => {
    const user = userEvent.setup();
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return UNAUTH;
      if (c.path === "/v1/auth/options") return OPEN;
      if (c.path === "/v1/auth/login")
        return { status: 403, body: { error: { code: "email_not_verified", message: "confirm your address" } } };
      if (c.path === "/v1/auth/verify/resend") return { status: 202, body: { message: "sent" } };
      return undefined;
    });
    renderAt("/");
    await user.type(await screen.findByLabelText("Email"), "new@example.com");
    await user.type(screen.getByLabelText("Password"), GOOD);
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByText(/Confirm your email address first/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Send a new link" }));
    expect(await screen.findByText(/A new link is on its way/)).toBeInTheDocument();
    expect(calls.find((c) => c.path === "/v1/auth/verify/resend")?.body).toEqual({ email: "new@example.com" });
  });
});

describe("sign-up", () => {
  it("checks the form, then tells the person to look in their inbox", async () => {
    const user = userEvent.setup();
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return UNAUTH;
      if (c.path === "/v1/auth/options") return OPEN;
      if (c.path === "/v1/auth/signup") return { status: 202, body: { message: "check your email" } };
      return undefined;
    });
    renderAt("/signup");
    await user.click(await screen.findByRole("button", { name: "Create account" }));
    expect(screen.getByText("Enter your email address.")).toBeInTheDocument();
    expect(screen.getByText("Use at least 12 characters.")).toBeInTheDocument();
    expect(calls.some((c) => c.path === "/v1/auth/signup")).toBe(false);

    await user.type(screen.getByLabelText("Email"), "new@example.com");
    await user.type(screen.getByLabelText("Password"), GOOD);
    await user.click(screen.getByRole("button", { name: "Create account" }));
    expect(await screen.findByRole("heading", { name: "Check your email" })).toBeInTheDocument();
    expect(screen.getByText("new@example.com")).toBeInTheDocument();
    expect(calls.find((c) => c.path === "/v1/auth/signup")?.body).toEqual({ email: "new@example.com", password: GOOD });
  });

  it("says so when sign-up is off", async () => {
    mockApi((c) => (c.path === "/v1/auth/me" ? UNAUTH : c.path === "/v1/auth/options" ? CLOSED : undefined));
    renderAt("/signup");
    expect(await screen.findByText(/Accounts can't be created here/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Create account" })).toBeNull();
  });

  it("leads a signed-in person on", async () => {
    mockApi((c) => (c.path === "/v1/auth/me" ? { body: ME } : undefined));
    renderAt("/signup");
    await waitFor(() => expect(window.location.pathname).toBe("/"));
  });
});

describe("links from emails", () => {
  it("confirms the address once", async () => {
    const { calls } = mockApi((c: ApiCall) => {
      if (c.path === "/v1/auth/verify") return { body: { verified: true, email: "new@example.com" } };
      return undefined;
    });
    renderAt("/verify?token=abc");
    expect(await screen.findByRole("heading", { name: "Address confirmed" })).toBeInTheDocument();
    const posts = calls.filter((c) => c.path === "/v1/auth/verify");
    expect(posts).toHaveLength(1);
    expect(posts[0].body).toEqual({ token: "abc" });
  });

  it("explains an expired link", async () => {
    mockApi((c) =>
      c.path === "/v1/auth/verify"
        ? { status: 400, body: { error: { code: "invalid_token", message: "bad" } } }
        : undefined,
    );
    renderAt("/verify?token=old");
    expect(await screen.findByRole("alert")).toHaveTextContent(/invalid, already used or expired/);
  });

  it("sets a new password from a reset link", async () => {
    const user = userEvent.setup();
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/password/reset") return { body: { reset: true } };
      return undefined;
    });
    renderAt("/reset?token=t1");
    await user.type(await screen.findByLabelText("New password"), GOOD);
    await user.type(screen.getByLabelText("New password again"), "something else entirely");
    await user.click(screen.getByRole("button", { name: "Set password" }));
    expect(screen.getByText("The two passwords differ.")).toBeInTheDocument();
    expect(calls.some((c) => c.path === "/v1/auth/password/reset")).toBe(false);

    await user.clear(screen.getByLabelText("New password again"));
    await user.type(screen.getByLabelText("New password again"), GOOD);
    await user.click(screen.getByRole("button", { name: "Set password" }));
    expect(await screen.findByRole("heading", { name: "Password changed" })).toBeInTheDocument();
    expect(calls.find((c) => c.path === "/v1/auth/password/reset")?.body).toEqual({ token: "t1", password: GOOD });
  });

  it("asks for a reset link without telling whether the address has an account", async () => {
    const user = userEvent.setup();
    mockApi((c) => {
      if (c.path === "/v1/auth/me") return UNAUTH;
      if (c.path === "/v1/auth/options") return OPEN;
      if (c.path === "/v1/auth/password/forgot") return { status: 202, body: { message: "sent" } };
      return undefined;
    });
    renderAt("/forgot");
    await user.type(await screen.findByLabelText("Email"), "who@example.com");
    await user.click(screen.getByRole("button", { name: "Send link" }));
    expect(await screen.findByText(/If/)).toHaveTextContent("If who@example.com has an account");
  });
});

describe("account page", () => {
  it("changes the password and reports a wrong current one", async () => {
    const user = userEvent.setup();
    const { calls } = mockApi((c) => {
      if (c.path === "/v1/auth/me") return { body: ME };
      if (c.path === "/v1/auth/password") {
        const b = c.body as { current_password: string };
        if (b.current_password !== "the old one!") return { status: 403, body: { error: { code: "forbidden", message: "x" } } };
        return { status: 204 };
      }
      return undefined;
    });
    renderAt("/account");
    await user.type(await screen.findByLabelText("Current password"), "wrong");
    await user.type(screen.getByLabelText("New password"), GOOD);
    await user.type(screen.getByLabelText("New password again"), GOOD);
    await user.click(screen.getByRole("button", { name: "Change password" }));
    expect(await screen.findByText("The current password is wrong.")).toBeInTheDocument();

    await user.clear(screen.getByLabelText("Current password"));
    await user.type(screen.getByLabelText("Current password"), "the old one!");
    await user.click(screen.getByRole("button", { name: "Change password" }));
    expect(await screen.findByText(/every other sign-in was ended/)).toBeInTheDocument();
    expect(calls.filter((c) => c.path === "/v1/auth/password").at(-1)?.body).toEqual({
      current_password: "the old one!",
      new_password: GOOD,
    });
    // Still signed in: the page and the header stay.
    expect(screen.getByRole("link", { name: /ada@example.com/ })).toHaveAttribute("href", "/account");
  });
});
