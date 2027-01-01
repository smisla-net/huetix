import { SupportError } from "./owner-cookie/checkout-support-inbox.ts";
import type { Owner, OwnerSessionView } from "./owner.ts";

export type ProjectSupportSection = "inbox" | "support";
export type ProjectSupportSource = Pick<Owner, "getSnapshot" | "supportConversations">;
type Source = ProjectSupportSource;
export type ProjectSupportVisit = Readonly<{ projectID:string; section:ProjectSupportSection }>;
const activeVisits = new WeakMap<Source, Readonly<{visit:ProjectSupportVisit; session:OwnerSessionView}>>();
type Session = Extract<OwnerSessionView, {kind:"authenticated"}>;
type Ready = Extract<Session["directory"], {kind:"ready"}>;
type ConversationState = Extract<Awaited<ReturnType<Owner["supportConversations"]>>, {kind:"enabled"}>;
type Reader = ConversationState["conversations"];
type Page = Awaited<ReturnType<Reader["list"]>>;

type PlainKind = "stale" | "refused" | "unavailable" | "installation_off" | "project_off";
export type ProjectSupportView = Readonly<{kind:PlainKind}> | Readonly<{kind:"enabled" | "empty"; current:()=>boolean}> | Readonly<{
  kind:"populated"; reader:Reader; page:Page; current:()=>boolean;
}>;

/** The host does not select a project via props or URL. The captured owner
 * directory generation supplies the admitted selected active project. */
export function selectedSupportProject(session:OwnerSessionView) {
  if (session.kind !== "authenticated" || session.directory.kind !== "ready") return;
  const directory: Ready = session.directory;
  return directory.items.find(p => p.id === directory.selected && p.state === "active");
}

/** Capture the real selected project on the approved menu action. Never create
 * a visit from a query, hash, storage value or directory update. */
export function enterProjectSupport(owner:Source, projectID:string, section:ProjectSupportSection) {
  const session=owner.getSnapshot(), project=selectedSupportProject(session);
  if(!project || project.id!==projectID || /^prj_[0-9a-f]{32}$/.exec(projectID)?.[0]!==projectID ||
    (section!=="support"&&section!=="inbox")) return;
  const visit=Object.freeze({projectID,section});
  activeVisits.set(owner,{visit,session});
  return visit;
}

export function currentProjectSupportVisit(owner:Source, visit:ProjectSupportVisit, session=owner.getSnapshot()) {
  const active=activeVisits.get(owner);
  if(active?.visit!==visit || active.session!==session || owner.getSnapshot()!==session) return;
  const project=selectedSupportProject(session);
  return project?.id===visit.projectID?project:undefined;
}

export function leaveProjectSupport(owner:Source, visit:ProjectSupportVisit) {
  if(activeVisits.get(owner)?.visit===visit)activeVisits.delete(owner);
}

export async function readProjectSupportVisit(owner:Source, visit:ProjectSupportVisit, signal:AbortSignal):Promise<ProjectSupportView>{
  const active=activeVisits.get(owner);
  if(!active || signal.aborted || !currentProjectSupportVisit(owner,visit,active.session))return {kind:"stale"};
  const current=()=>!!currentProjectSupportVisit(owner,visit,active.session);
  const result=await readProjectSupport(owner,active.session,visit.section,signal,current);
  return signal.aborted || !current()?{kind:"stale"}:result;
}

/** Use the visit-bound entry for the Huetix project host. Stock adapter only. */
// Existing inbox POST is a bodyless read. No write/contact/reply route here.
export async function readProjectSupport(
  owner: Source, session: OwnerSessionView, section: ProjectSupportSection, signal: AbortSignal,
  admitted:()=>boolean=()=>true,
): Promise<ProjectSupportView> {
  const live = () => !signal.aborted && session === owner.getSnapshot() && admitted();
  const project = live() ? selectedSupportProject(session) : undefined;
  if (!project) return {kind:"stale"};
  let reader: Reader | undefined;
  const current = () => live() && !!reader?.current();
  try {
    const status = await owner.supportConversations(project.id,signal);
    if (!live()) return {kind:"stale"};
    switch (status.kind) {
      case "refused": case "unavailable": case "installation_off": case "project_off":
        return {kind:status.kind};
      case "enabled":
        reader=status.conversations;
        break;
    }
    if (!reader || reader.projectID !== project.id || !current()) return {kind:"stale"};
    if (section === "support") return {kind:"enabled",current};
    const page = await reader.list(signal, undefined, true);
    if (!current()) return {kind:"stale"};
    if (page.items.length || page.before !== undefined) return {kind:"populated",reader,page,current};
    return {kind:"empty",current};
  } catch(error) {
    if (!live() || reader && !reader.current()) return {kind:"stale"};
    return {kind:error instanceof SupportError && error.message === "refused" ? "refused" : "unavailable"};
  }
}
