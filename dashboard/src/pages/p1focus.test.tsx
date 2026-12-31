// P1-5: which title gets the focus, and when. The journeys in a real browser are in e2e/.
import { act, fireEvent, render, screen } from "@testing-library/react";
import { PageTitle } from "../components/PageTitle";
import { ScrollArea } from "../components/ScrollArea";
import { Link, RouterProvider, useRouter } from "../lib/router";

function Pages() {
  const { location, navigate } = useRouter();
  return (
    <>
      <Link to="/a">A</Link>
      <Link to="/b">B</Link>
      <button onClick={() => navigate("/a?period=7d")}>Period</button>
      <div id="content">
        <input aria-label="Name" />
        {location.path === "/late" ? null : <PageTitle key={location.path} title={location.path} of="Shop" />}
      </div>
    </>
  );
}

const go = (path: string) => window.history.pushState(null, "", path);
const show = (path: string) => {
  go(path);
  render(
    <RouterProvider>
      <Pages />
    </RouterProvider>,
  );
};
const title = () => screen.getByRole("heading", { level: 1 });

describe("page titles", () => {
  it("name the tab and take the focus on another page, but not on the first one", () => {
    show("/a");
    expect(document.title).toBe("/a · Shop · StreamScale");
    expect(title()).not.toHaveFocus();
    fireEvent.click(screen.getByRole("link", { name: "B" }));
    expect(title()).toHaveTextContent("/b: Shop");
    expect(title()).toHaveFocus();
    expect(document.title).toBe("/b · Shop · StreamScale");
  });

  it("leave the focus on a filter of the same page", () => {
    show("/a");
    const period = screen.getByRole("button", { name: "Period" });
    period.focus();
    fireEvent.click(period);
    expect(window.location.search).toBe("?period=7d");
    expect(period).toHaveFocus();
  });

  it("do not interrupt somebody who types when the page appears late", () => {
    show("/late");
    act(() => screen.getByRole("textbox").focus());
    fireEvent.click(screen.getByRole("link", { name: "A" }));
    expect(screen.getByRole("textbox")).toHaveFocus();
  });
});

describe("a table's frame", () => {
  const sizes = (scroll: number) => vi.spyOn(HTMLElement.prototype, "scrollWidth", "get").mockReturnValue(scroll);
  afterEach(() => vi.restoreAllMocks());

  it("can be reached with the keyboard only while it scrolls", () => {
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(300);
    sizes(300);
    const { unmount } = render(<ScrollArea label="Pages">x</ScrollArea>);
    expect(screen.queryByRole("group")).toBeNull();
    unmount();
    sizes(900);
    render(<ScrollArea label="Pages">x</ScrollArea>);
    expect(screen.getByRole("group", { name: "Pages" })).toHaveAttribute("tabindex", "0");
  });
});
