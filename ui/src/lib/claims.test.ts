import { describe, expect, it } from "vitest";
import {
  bindingRequestSentence,
  claimCautions,
  isBindingRequest,
  claimCertificateBadge,
  claimDeletionOutcome,
  claimDeletionWarning,
  claimProvenanceIn,
  claimStageSentence,
  deletionGatedByName,
  destroysData,
  destroysDataRefusal,
  mayDestroyData,
  mayPromoteRecovery,
  promoteRefusal,
} from "./claims";
import type { Claim, ClaimStage } from "./api";
import type { Caller } from "./policy";

// The one escalation on the claims surface (#320): `deletionPolicy: Delete`
// is the admin's at both ends, and the dashboard has to know it as well as
// the API does — a Delete option offered to somebody the API will refuse is
// the lie `policy.ts` exists to avoid.

const developer: Caller = { platform: "member", project: "developer", projectName: "shop" };
const admin: Caller = { platform: "member", project: "admin", projectName: "shop" };
const viewer: Caller = { platform: "member", project: "viewer", projectName: "shop" };
const operator: Caller = { platform: "operator", projectName: "shop" };
const stranger: Caller = { platform: "member", projectName: "shop" };

describe("what a claim's policy does to its data", () => {
  it("only Delete destroys it", () => {
    expect(destroysData({ deletionPolicy: "Delete" })).toBe(true);
    expect(destroysData({ deletionPolicy: "Retain" })).toBe(false);
    // No policy at all is the CRD's default, which is Retain.
    expect(destroysData({})).toBe(false);
  });
});

describe("who may destroy it", () => {
  it("is the admin, and the operator who holds admin everywhere", () => {
    expect(mayDestroyData(admin)).toBe(true);
    expect(mayDestroyData(operator)).toBe(true);
  });

  it("is not the developer whose day job the rest of the claim is", () => {
    expect(mayDestroyData(developer)).toBe(false);
    expect(mayDestroyData(viewer)).toBe(false);
    expect(mayDestroyData(stranger)).toBe(false);
  });

  it("says why in the words the API refuses in, naming the field and the role", () => {
    const refusal = destroysDataRefusal(developer, "asking for a claim that destroys its database");
    expect(refusal).toContain("you have developer on shop");
    expect(refusal).toContain("needs admin");
    expect(refusal).toContain("deletionPolicy Delete");
  });

  it("says nothing to somebody who may", () => {
    expect(destroysDataRefusal(admin, "asking for a claim that destroys its database")).toBeUndefined();
  });

  it("names no role for somebody who holds none", () => {
    expect(destroysDataRefusal(stranger, "deleting a claim that destroys its bucket")).toContain("no role on shop");
  });
});

describe("the delete confirmation", () => {
  it("is gated on typing the name exactly when the data goes with the claim", () => {
    expect(deletionGatedByName({ deletionPolicy: "Delete" })).toBe(true);
    expect(deletionGatedByName({ deletionPolicy: "Retain" })).toBe(false);
    expect(deletionGatedByName(null)).toBe(false);
  });
});

// The second escalation (#247): recovering a claim to a point in time makes a
// sibling database and is the developer's, and promoting that sibling over
// the claim's own is the admin's. Same reason as above — the route's row is
// the floor and the escalation is the handler's — so the dashboard has to
// know it as well as the API does.
describe("who may promote a recovery", () => {
  it("is the admin, and the operator who holds admin everywhere", () => {
    expect(mayPromoteRecovery(admin)).toBe(true);
    expect(mayPromoteRecovery(operator)).toBe(true);
  });

  it("is not the developer, whose half of this is recovering", () => {
    expect(mayPromoteRecovery(developer)).toBe(false);
    expect(mayPromoteRecovery(viewer)).toBe(false);
    expect(mayPromoteRecovery(stranger)).toBe(false);
  });

  it("says why in the words the API refuses in", () => {
    const refusal = promoteRefusal(developer);
    expect(refusal).toContain("you have developer on shop");
    expect(refusal).toContain("needs admin");
    // What it does is the reason it needs the role, and the refusal says both.
    expect(refusal).toContain("every environment of this project reads");
    expect(refusal).toContain("displaces is kept");
  });

  it("says nothing to somebody who may", () => {
    expect(promoteRefusal(admin)).toBeUndefined();
  });
});

// A bound claim that covers less than it looks like it does (#405). The
// screen has one place for "this is wrong" already — the refusal a Failed
// claim carries — and this is the other half: bound, correct, and still worth
// reading.
describe("the cautions a bound claim carries", () => {
  const serveCoverage = {
    type: "ServeCoverage",
    status: "False",
    severity: "warning" as const,
    reason: "ServeCoversWebOnly",
    message: "serve mode syncs one URL per environment — agent-worker, transit-worker",
    lastTransitionTime: "2026-09-05T00:00:00Z",
  };

  it("carries the claim's name and the condition's own words", () => {
    const cautions = claimCautions([{ name: "shop-inngest", conditions: [serveCoverage] }]);
    expect(cautions).toHaveLength(1);
    expect(cautions[0].claim).toBe("shop-inngest");
    expect(cautions[0].message).toContain("transit-worker");
    expect(cautions[0].key).toBe("shop-inngest-ServeCoverage");
  });

  // The severity is the API's call, not the status's: this is the whole of
  // why the field exists (#436).
  it("leaves a setting somebody chose and a satisfied condition alone", () => {
    expect(
      claimCautions([
        {
          name: "shop-inngest",
          conditions: [
            {
              type: "AppConnected",
              status: "Unknown",
              severity: "info",
              reason: "NotReported",
              message: "this Inngest publishes no app inventory",
              lastTransitionTime: "2026-09-05T00:00:00Z",
            },
            {
              type: "Ready",
              status: "True",
              severity: "none",
              reason: "Bound",
              message: "claim shop-inngest bound",
              lastTransitionTime: "2026-09-05T00:00:00Z",
            },
          ],
        },
      ]),
    ).toEqual([]);
  });

  it("leaves a fault to the refusal the screen already prints", () => {
    expect(
      claimCautions([
        {
          name: "shop-db",
          conditions: [
            {
              type: "Ready",
              status: "False",
              severity: "error",
              reason: "RequirementsUnsatisfiable",
              message: "no connection offers postgres 17",
              lastTransitionTime: "2026-09-05T00:00:00Z",
            },
          ],
        },
      ]),
    ).toEqual([]);
  });

  it("says nothing about a claim with no conditions at all", () => {
    expect(claimCautions([{ name: "shop-cache" }])).toEqual([]);
  });
});

// A binding to another project's offering provisions nothing, so both
// sentences about deleting one have to say that rather than falling through
// to the database's, which would tell somebody their data was about to go.
describe("deleting a binding to another project's offering", () => {
  const binding: Claim = {
    name: "prices",
    project: "checkout",
    connection: "",
    type: "service",
    createdAt: "2026-09-07T00:00:00Z",
    service: { project: "pricing", offering: "pricing-api", bindings: [] },
  };

  it("says the offering carries on being offered", () => {
    expect(claimDeletionOutcome(binding)).toContain("carries on being offered");
  });

  it("names what it binds, and promises nothing about data", () => {
    const warning = claimDeletionWarning(binding);
    expect(warning).toContain("pricing/pricing-api");
    expect(warning).not.toContain("DATA");
  });
});

describe("claimCertificateBadge", () => {
  const condition = (status: "True" | "False", reason: string) => ({
    type: "ServerCertificate",
    status,
    reason,
    severity: status === "True" ? ("none" as const) : ("info" as const),
    message: `signed by ${reason}`,
    lastTransitionTime: "2026-09-07T00:00:00Z",
  });

  it("says the platform's own CA signed it", () => {
    expect(claimCertificateBadge({ conditions: [condition("True", "PlatformCA")] })).toEqual({
      label: "TLS: platform CA",
      color: "neutral",
      title: "signed by PlatformCA",
    });
  });

  it("marks a database still on an authority of its own", () => {
    expect(claimCertificateBadge({ conditions: [condition("False", "ProviderCA")] })).toEqual({
      label: "TLS: its own CA",
      color: "warning",
      title: "signed by ProviderCA",
    });
  });

  it("says nothing about a claim whose provider does not say", () => {
    expect(claimCertificateBadge({})).toBeNull();
    expect(claimCertificateBadge({ conditions: [] })).toBeNull();
  });
});

// Asking to bind, and being answered (#495). The sentence is read on the
// *consumer's* screen, where the person reading it cannot act on it — the
// grant is the providing project's — so each of these is a statement of fact
// rather than an instruction.
describe("what a binding is waiting for", () => {
  const claim = (state: string, reason?: string): Claim => ({
    name: "prices",
    project: "shop",
    connection: "",
    type: "service",
    createdAt: "2026-09-07T00:00:00Z",
    service: {
      project: "pricing",
      offering: "pricing-api",
      bindings: [],
      grant: { state, ...(reason ? { reason } : {}) },
    },
  });

  it("says who has not answered yet", () => {
    const said = bindingRequestSentence(claim("requested"));
    expect(said).toContain("pricing");
    expect(said).toContain("pricing/pricing-api");
    expect(said).toContain("waiting");
  });

  it("carries the refusal in the provider's own words", () => {
    expect(bindingRequestSentence(claim("denied", "we are retiring this offering"))).toContain(
      "we are retiring this offering",
    );
  });

  it("says so when a refusal came with none", () => {
    expect(bindingRequestSentence(claim("denied"))).toContain("no reason was given");
  });

  // The rule the two claim tables follow: a refused binding is `Failed`, so
  // without this it would draw twice — once as a refusal of the platform's
  // and once as the provider's answer.
  it("is the row a waiting or refused binding belongs to, and nothing else's", () => {
    expect(isBindingRequest(claim("requested"))).toBe(true);
    expect(isBindingRequest(claim("denied", "not yet"))).toBe(true);
    expect(isBindingRequest(claim("approved"))).toBe(false);
    expect(
      isBindingRequest({
        name: "shop-db",
        project: "shop",
        connection: "postgres",
        type: "postgres",
        createdAt: "2026-09-07T00:00:00Z",
        phase: "Failed",
      }),
    ).toBe(false);
  });

  it("says nothing about a binding nobody had to answer for", () => {
    expect(bindingRequestSentence(claim("approved"))).toBe("");
    expect(
      bindingRequestSentence({
        name: "prices",
        project: "shop",
        connection: "",
        type: "service",
        createdAt: "2026-09-07T00:00:00Z",
        service: { project: "pricing", offering: "pricing-api", bindings: [] },
      }),
    ).toBe("");
  });
});

describe("what a stage reads", () => {
  const stage = (over: Partial<ClaimStage>): ClaimStage => ({
    environment: "shop-staging",
    reads: "production",
    shared: true,
    hasOwn: false,
    ...over,
  });
  const say = (over: Partial<ClaimStage>) => claimStageSentence({ type: "postgres" }, stage(over));

  it("is said as what is true now, not as what was asked for", () => {
    expect(say({})).toBe("shares production's database");
    expect(say({ shared: false })).toBe("reads production's database until its own is ready");
    expect(say({ shared: false, reads: "own", hasOwn: true })).toBe("has its own database");
    expect(say({ shared: false, reads: "nothing" })).toBe("has no database yet");
  });

  it("does not call a stage's own data production's", () => {
    const claim = {
      name: "shop-db",
      type: "postgres",
      dataProvenance: "production",
      stages: [stage({ reads: "own", hasOwn: true, shared: false, dataProvenance: "synthetic" })],
    } as Claim;
    expect(claimProvenanceIn(claim, "shop-staging")).toBe("synthetic");
    expect(claimProvenanceIn(claim, "shop-production")).toBe("production");
    claim.stages![0]!.reads = "production";
    expect(claimProvenanceIn(claim, "shop-staging")).toBe("production");
  });
});
