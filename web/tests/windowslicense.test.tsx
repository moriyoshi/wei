import { describe, expect, it } from "vitest";
import {
  BUY_CLIENT_URL,
  BUY_SERVER_URL,
  buyLabel,
  buyUrl,
  evaluationOf,
  licenseIsUrgent,
  licenseText,
} from "../src/components/WindowsLicense";

const L = (o: object) => ({ edition: "ServerStandardEval", evaluation: true, server: true, ...o });

describe("licenseText", () => {
  it("words an evaluation", () => {
    expect(licenseText(L({}))).toBe("Evaluation");
    expect(licenseText(L({ days_left: 120 }))).toBe("Evaluation, 120 days left");
    expect(licenseText(L({ days_left: 1 }))).toBe("Evaluation, 1 day left");
    expect(licenseText(L({ days_left: 0 }))).toBe("Evaluation, less than a day left");
    expect(licenseText(L({ days_left: 0, expired: true }))).toBe("Evaluation expired");
  });
  it("says nothing of a licensed edition", () => {
    expect(licenseText(L({ evaluation: false, edition: "ServerStandard" }))).toBe("");
  });
});

describe("urgency", () => {
  it("warns under 14 days and when expired, not when the end is unknown", () => {
    expect(licenseIsUrgent(L({ days_left: 13 }))).toBe(true);
    expect(licenseIsUrgent(L({ days_left: 14 }))).toBe(false);
    expect(licenseIsUrgent(L({ days_left: 0, expired: true }))).toBe(true);
    expect(licenseIsUrgent(L({}))).toBe(false);
  });
});

describe("the button", () => {
  it("is for evaluations only", () => {
    expect(evaluationOf({})).toBeUndefined();
    expect(evaluationOf({ windows_license: L({ evaluation: false }) })).toBeUndefined();
    expect(evaluationOf({ windows_license: L({}) })).toBeDefined();
  });
  it("links to Microsoft's page for the edition", () => {
    expect(buyUrl(L({}))).toBe(BUY_SERVER_URL);
    expect(buyUrl(L({ server: false, edition: "EnterpriseEval" }))).toBe(BUY_CLIENT_URL);
    expect(buyLabel(L({}))).toBe("Buy a Windows Server license (opens microsoft.com)");
    expect(buyLabel(L({ server: false }))).toBe("Buy a Windows license (opens microsoft.com)");
    for (const u of [BUY_SERVER_URL, BUY_CLIENT_URL]) expect(new URL(u).hostname).toBe("www.microsoft.com");
  });
});
