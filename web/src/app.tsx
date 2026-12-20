import { createEffect, onCleanup, Show, type ParentProps } from "solid-js";
import { Navigate, Route, Router } from "@solidjs/router";
import { QueryClient, QueryClientProvider, useQueryClient } from "@tanstack/solid-query";
import { addedHere, offerLaunch, startedHere } from "./api/actions";
import { startStateStream } from "./api/events";
import { session } from "./api/session";
import { LoginScreen } from "./components/LoginScreen";
import { Shell } from "./components/Shell";
import { Empty } from "./components/ui";
import { toast } from "./lib/toasts";
import { oneLine } from "./lib/lifecycle";
import { label } from "./lib/rules";
import { ActivityPage, OperationPage } from "./pages/Activity";
import { AiClientsPage } from "./pages/AiClients";
import { BoxPage } from "./pages/Box";
import { BoxesPage } from "./pages/Boxes";
import { EnvironmentPage } from "./pages/Environments";
import { OverviewPage } from "./pages/Overview";
import { TailnetPage } from "./pages/Tailnet";
import { MachinePage } from "./pages/Machine";
import { A } from "@solidjs/router";

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: { retry: 1, refetchOnWindowFocus: false, staleTime: 5_000 },
  },
});

function NotFound() {
  return (
    <Empty page title="Page not found">
      <p>There's nothing at this address.</p>
      <A class="btn" href="/">
        Back to environments
      </A>
    </Empty>
  );
}

/** Starts the one state stream while signed in. */
function Live(p: ParentProps) {
  const qc = useQueryClient();
  createEffect(() => {
    if (!session.auth().signedIn) return;
    const s = startStateStream({
      qc,
      onFinished: (op) => {
        const where = [op.environment, ...(op.machines ?? [])].filter(Boolean).join(" / ");
        if (op.status === "failed") {
          toast({
            kind: "error",
            text: `${label(op.action)} failed${where ? ` on ${where}` : ""}.${op.error ? ` ${oneLine(op.error, 400)}` : ""}`,
            href: `/activity/${op.id}`,
            linkLabel: "View log",
          });
        } else if (op.action === "box_add" && op.status === "succeeded" && startedHere.has(op.id)) {
          void offerLaunch(qc, addedHere.get(op.id));
        } else if (startedHere.has(op.id)) {
          toast({
            kind: "success",
            text: `${label(op.action)} ${op.status === "cancelled" ? "was cancelled" : "finished"}${where ? ` on ${where}` : ""}.`,
            href: `/activity/${op.id}`,
            linkLabel: "View log",
          });
        }
      },
    });
    onCleanup(s.stop);
  });
  return <>{p.children}</>;
}

function Gate(p: ParentProps) {
  // The router stays mounted while the login screen shows, so the address is kept
  // and signing in again returns to the same page.
  return (
    <Show when={signedOut()} keyed fallback={<SignedInShell>{p.children}</SignedInShell>}>
      {(a) => <LoginScreen reason={a.reason} detail={a.detail} />}
    </Show>
  );
}

function SignedInShell(p: ParentProps) {
  return (
    <Live>
      <Shell>{p.children}</Shell>
    </Live>
  );
}

function signedOut() {
  const a = session.auth();
  return a.signedIn ? undefined : a;
}

export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <Router root={Gate}>
        <Route path="/" component={OverviewPage} />
        <Route path="/environments/:env/:tab?" component={EnvironmentPage} />
        <Route path="/environments/:env/machines/:machine/:tab?" component={MachinePage} />
        <Route path="/boxes" component={BoxesPage} />
        <Route path="/boxes/:id" component={BoxPage} />
        <Route path="/activity" component={ActivityPage} />
        <Route path="/activity/:id" component={OperationPage} />
        <Route path="/ai/:id?" component={AiClientsPage} />
        <Route path="/tailnet" component={TailnetPage} />
        <Route path="/host" component={() => <Navigate href="/#host" />} />
        <Route path="*" component={NotFound} />
      </Router>
    </QueryClientProvider>
  );
}
