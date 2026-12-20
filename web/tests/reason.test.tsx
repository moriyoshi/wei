import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { ReasonButton } from "../src/components/Reason";
import { Badge, KeyBadges, StatusBadge } from "../src/components/ui";

describe("ReasonButton", () => {
  it("stays on the keyboard path when off, says why, and does nothing", async () => {
    const onClick = vi.fn();
    render(() => (
      <ReasonButton class="small" enabled={false} reason="It isn't running." onClick={onClick}>
        Run all...
      </ReasonButton>
    ));
    const b = screen.getByRole("button", { name: "Run all..." }) as HTMLButtonElement;
    expect(b.disabled).toBe(false);
    expect(b.getAttribute("aria-disabled")).toBe("true");
    expect(b.getAttribute("title")).toBe("It isn't running.");
    expect(document.getElementById(b.getAttribute("aria-describedby")!)?.textContent).toBe("It isn't running.");
    b.focus();
    expect(document.activeElement).toBe(b);
    await userEvent.click(b);
    expect(onClick).not.toHaveBeenCalled();
  });

  it("acts when on, and shows the reason as a hint when asked to", async () => {
    const onClick = vi.fn();
    const { unmount } = render(() => (
      <ReasonButton enabled onClick={onClick}>
        Go
      </ReasonButton>
    ));
    await userEvent.click(screen.getByRole("button", { name: "Go" }));
    expect(onClick).toHaveBeenCalledOnce();
    expect(screen.getByRole("button", { name: "Go" }).getAttribute("aria-disabled")).toBeNull();
    unmount();
    render(() => (
      <ReasonButton enabled={false} reason="Not now." visible onClick={onClick}>
        Go
      </ReasonButton>
    ));
    expect(screen.getByText("Not now.").className).toBe("hint");
  });
});

describe("badges", () => {
  it("puts the tone on the pill and passes the rest through", () => {
    render(() => (
      <Badge tone="warn" class="extra" title="why" data-testid="b">
        Hi
      </Badge>
    ));
    const b = screen.getByTestId("b");
    expect(b.className).toBe("badge warn extra");
    expect(b.getAttribute("title")).toBe("why");
    expect(screen.getByText("Hi")).toBe(b);
  });

  it("says a status in words, or as written, and an unknown one without a tone", () => {
    render(() => (
      <>
        <StatusBadge status="succeeded" />
        <StatusBadge status="failed" raw />
        <StatusBadge status="waiting" raw />
      </>
    ));
    expect(screen.getByText("Succeeded").className).toBe("badge ok");
    expect(screen.getByText("failed").className).toBe("badge bad");
    expect(screen.getByText("waiting").className).toBe("badge");
  });

  it("says a kept key in one set of words", () => {
    render(() => <KeyBadges ephemeral held={false} />);
    expect(screen.getByText("Kept").className).toBe("badge ok");
    expect(screen.getByText("ephemeral").className).toBe("badge info");
    expect(screen.getByText("not held by the host program").className).toBe("badge warn");
  });
});
