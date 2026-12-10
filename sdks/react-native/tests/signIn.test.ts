import { ConnectorSignInError } from "@stream-io/stream-agents/react";

import { AIClientIdentity } from "../src/tools/AIClientIdentity";
import { authSessionSignIn } from "../src/tools/authSessionSignIn";

type Person = "connects" | "denies" | "closes" | Error;

// The platform's web authentication session and the router's launch page, as far as a sign-in
// reaches them: the session only comes back on a bare scheme (any other never matches, so the
// person ends up closing it), and the launch page needs the handoff token in its fragment.
const browser = (person: Person) => ({
  installId: () => "ios-ABC",
  openAuthSession: async (url: string, scheme: string) => {
    if (person instanceof Error) throw person;
    if (!/^[a-z][a-z0-9+.-]*$/i.test(scheme) || person === "closes") return "";
    const hasToken = url.split("#")[1]?.startsWith("handoff_token=") ?? false;
    const status = !hasToken ? "failed" : person === "connects" ? "connected" : "denied";
    return `${scheme}://signed-in?connection_id=conn-1&status=${status}`;
  },
});

let mockAgent: ReturnType<typeof browser> | { installId: () => string } | null = null;
jest.mock("../src/native-specs/NativeStreamAgentsAgent", () => ({
  __esModule: true,
  get default() {
    return mockAgent;
  },
}));

// The page `AgentSessionState` hands `signIn`: the router's launch page, its token in the fragment.
const launchPage = "https://router.example.com/launch/abc#handoff_token=a%2Bb";

afterEach(() => {
  mockAgent = null;
});

describe("authSessionSignIn", () => {
  it("opens the launch page as it is handed over, token and all, and says the person signed in", async () => {
    mockAgent = browser("connects");
    await expect(authSessionSignIn({ callbackScheme: "myapp" })(launchPage)).resolves.toBe(true);
  });

  it("says the person didn't sign in when they declined at the provider or closed the sheet", async () => {
    mockAgent = browser("denies");
    await expect(authSessionSignIn({ callbackScheme: "myapp" })(launchPage)).resolves.toBe(false);
    mockAgent = browser("closes");
    await expect(authSessionSignIn({ callbackScheme: "myapp" })(launchPage)).resolves.toBe(false);
  });

  it("takes the app's scheme written as the start of a URL", async () => {
    mockAgent = browser("connects");
    for (const written of ["myapp://", "myapp:", " myapp:/ "]) {
      await expect(authSessionSignIn({ callbackScheme: written })(launchPage)).resolves.toBe(true);
    }
  });

  it("rejects with why when the session couldn't open, or the app was built without the native code", async () => {
    mockAgent = browser(new Error("No browser"));
    const failed = authSessionSignIn({ callbackScheme: "myapp" })(launchPage);
    await expect(failed).rejects.toBeInstanceOf(ConnectorSignInError);
    await expect(failed).rejects.toMatchObject({ message: "No browser", reason: "failed" });

    mockAgent = null;
    await expect(authSessionSignIn({ callbackScheme: "myapp" })(launchPage)).rejects.toMatchObject({
      reason: "unavailable",
    });
  });
});

describe("AIClientIdentity", () => {
  it("is the install id the native module keeps", () => {
    mockAgent = browser("connects");
    expect(AIClientIdentity.installId()).toBe("ios-ABC");
  });

  it("lives in memory, unchanged, when the native module has none", () => {
    mockAgent = {
      installId: () => {
        throw new Error("not linked");
      },
    };
    const first = AIClientIdentity.installId();
    expect(first).toMatch(/^(ios|android)-[0-9a-f]{32}$/);
    mockAgent = null;
    expect(AIClientIdentity.installId()).toBe(first);
  });
});
