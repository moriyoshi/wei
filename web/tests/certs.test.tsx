import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { CertUpstreamRequest } from "../src/api/types";
import { UpstreamCard } from "../src/components/CertRequests";
import { fail, renderApp, signIn, stubApi, sync } from "./helpers";

const req: CertUpstreamRequest = {
  id: "u1",
  host: "registry.corp.example",
  port: 443,
  machines: ["web", "db"],
  error: "x509: certificate signed by unknown authority",
  subject: "CN=Corp Root CA,O=Corp",
  issuer: "",
  self_signed: true,
  fingerprint: "ab".repeat(32),
  not_after: "2030-01-01T00:00:00Z",
  is_ca: true,
  certificate: "-----BEGIN CERTIFICATE-----\nTU9DSw==\n-----END CERTIFICATE-----\n",
  attempts: 3,
  first_at: "2026-01-01T00:00:10Z",
  last_at: "2026-01-01T00:00:20Z",
};

describe("UpstreamCard", () => {
  it("shows what the server showed, and what trusting means", async () => {
    await signIn();
    renderApp(() => <UpstreamCard req={req} env="shop" />);
    const card = await screen.findByTestId("cert-request");
    expect(card.textContent).toContain("web and db");
    expect(card.textContent).toContain("registry.corp.example:443");
    expect(screen.getByTestId("cert-request-subject").textContent).toBe("CN=Corp Root CA,O=Corp");
    expect(screen.getByTestId("cert-request-issuer").textContent).toBe("itself (self-signed)");
    expect(screen.getByTestId("cert-request-fingerprint").textContent).toMatch(/^(AB:){31}AB$/);
    expect(screen.getByTestId("cert-request-error").textContent).toContain("unknown authority");
    expect(screen.getByTestId("cert-request-meaning").textContent).toContain("registry.corp.example only");
    expect(screen.getByRole("button", { name: "Trust for registry.corp.example" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Dismiss" })).toBeTruthy();
  });

  it("trusts for the request's name, and sends nothing else", async () => {
    await signIn();
    const calls = stubApi((url, init) =>
      url === "/wei/1.0/environments/shop/certs/requests/u1" && init.method === "POST" ? sync({}) : undefined,
    );
    renderApp(() => <UpstreamCard req={req} env="shop" />);
    await userEvent.click(await screen.findByRole("button", { name: "Trust for registry.corp.example" }));
    await waitFor(() =>
      expect(screen.getByTestId("cert-request-note").textContent).toBe("Trusted for registry.corp.example"),
    );
    const post = calls.find((c) => c.init.method === "POST")!;
    expect(JSON.parse(String(post.init.body))).toEqual({ decision: "trust" });
    expect(screen.queryByRole("button", { name: "Dismiss" })).toBeNull();
  });

  it("dismisses, and shows the daemon's refusal as it comes", async () => {
    await signIn();
    stubApi((url, init) =>
      url === "/wei/1.0/environments/shop/certs/requests/u1" && init.method === "POST"
        ? fail(403, "this is not done over plain http from another computer", { code: "insecure_origin" })
        : undefined,
    );
    renderApp(() => <UpstreamCard req={req} env="shop" />);
    await userEvent.click(await screen.findByRole("button", { name: "Dismiss" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("plain http");
    // still answerable: the refusal changed nothing
    expect(screen.getByRole("button", { name: "Dismiss" })).toBeTruthy();
  });

  it("waits for the environment before it lets a person answer", async () => {
    await signIn();
    renderApp(() => <UpstreamCard req={req} env={undefined} />);
    const trust = (await screen.findByRole("button", { name: "Trust for registry.corp.example" })) as HTMLButtonElement;
    expect(trust.disabled).toBe(true);
  });

  it("draws text from a server as plain text", async () => {
    await signIn();
    const evil = { ...req, subject: "CN=<img src=x onerror=alert(1)>‮", host: "a.example" };
    renderApp(() => <UpstreamCard req={evil} env="shop" />);
    const subject = await screen.findByTestId("cert-request-subject");
    expect(subject.querySelector("img")).toBeNull();
    expect(subject.textContent).not.toContain("‮");
  });
});
