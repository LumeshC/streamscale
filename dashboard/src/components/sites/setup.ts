// P1-3: what is left to do after adding a website, worked out from the website itself.
import type { Site } from "../../api/sites";

export type StepId = "report" | "visitors" | "verify" | "checks";
/** open: the owner's turn. working: StreamScale is busy with it. waiting: another step comes first. */
export type StepState = "done" | "working" | "open" | "waiting";

export interface Step {
  id: StepId;
  title: string;
  state: StepState;
}

/** The first report counts once something was checked; one that read nothing does not. */
function reportState(s: Site): StepState {
  const r = s.latest_report;
  if (!r) return "open";
  if (r.status === "running") return "working";
  return r.status === "completed" || r.summary?.checked_pages ? "done" : "open";
}

/** collector: whether this StreamScale can count visitors at all; where it cannot, that step is not asked for. */
export function setupSteps(s: Site, collector = true): Step[] {
  const verified = !s.verification || s.verification.status === "verified";
  const steps: Step[] = [{ id: "report", title: "Get the first report", state: reportState(s) }];
  // Switched off is a decision, not something left to do.
  const counted = s.last_visit_at !== null || !s.tracking;
  if (counted || collector) steps.push({ id: "visitors", title: "Count your visitors", state: counted ? "done" : "open" });
  steps.push({ id: "verify", title: "Show that the website is yours", state: verified ? "done" : "open" });
  if (s.monitoring) {
    steps.push({
      id: "checks",
      title: "Watch for outages",
      state: s.monitoring.enabled ? "done" : s.verification?.status === "pending" ? "waiting" : "open",
    });
  }
  return steps;
}

export const nextStep = (steps: Step[]) => steps.find((s) => s.state === "open") ?? null;

/** Adding the website was the first step, so nobody starts at zero. */
export const progress = (steps: Step[]) => ({ done: 1 + steps.filter((s) => s.state === "done").length, all: 1 + steps.length });

const HIDDEN = "ss.setup.hidden";

function hiddenSites(): string[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(HIDDEN) ?? "[]");
    return Array.isArray(v) ? v.filter((x) => typeof x === "string") : [];
  } catch {
    return []; // storage unavailable or not ours
  }
}

/** Whether this browser was told that the open steps are not wanted. */
export const setupHidden = (siteId: string) => hiddenSites().includes(siteId);

export function hideSetup(siteId: string, hide: boolean) {
  const others = hiddenSites().filter((x) => x !== siteId);
  try {
    localStorage.setItem(HIDDEN, JSON.stringify(hide ? [...others, siteId] : others));
  } catch {
    /* storage unavailable: hidden until the page is loaded again */
  }
}
