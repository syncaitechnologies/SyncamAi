// Dev-only, synthetic UI fixture for Configuration > Site box (restart button).
// It never contacts the real API. ?box=offline shows an offline box and
// ?box=old a box too old to restart remotely.
import { StrictMode, useMemo, useState } from "react";
import { createRoot } from "react-dom/client";
import { SiteSettings } from "../src/SiteSettings";
import { restartFailure } from "../src/site-box-model";
import type { SiteKey, SyncamApi } from "../src/syncam-api";
import type { WorkspaceData } from "../src/use-workspace";
import { storeWorkspace } from "../src/workspace";
import "../src/styles.css";
import "../src/live.css";

const mode = new URLSearchParams(window.location.search).get("box") ?? "online";
const whatsApp = new URLSearchParams(window.location.search).get("wa") ?? "on";
storeWorkspace({ tenantId: "tenant-fixture", siteIds: [], roles: ["super_admin"] });
const site = { id: "site-fixture", name: "Fixture warehouse", timezone: "America/Toronto", status: "active" };
const seen = new Date(Date.now() - (mode === "offline" ? 45 : 1) * 60_000).toISOString();
const key: SiteKey = { id: "key-1", site_id: site.id, label: "Front desk PC", created_at: seen, last_seen_at: seen, camera_status: {}, box_public_key: "PEM", ...(mode === "old" ? {} : { box_version: "0.1.9" }) };

function Fixture() {
  const [log, setLog] = useState<string[]>([]);
  const [toast, setToast] = useState("");
  const [cameras, setCameras] = useState([
    { id: "cam-1111-fixture", site_id: site.id, name: "Gate 1" },
    { id: "cam-2222-fixture", site_id: site.id, name: "Camera 2" },
  ] as unknown as WorkspaceData["cameras"]);
  const api = useMemo(() => ({
    async retireCamera(id: string) {
      setLog((current) => [...current, `remove camera ${id}`]);
      setCameras((current) => current.filter((camera) => camera.id !== id));
    },
    siteId: site.id,
    async listSiteKeys() { return [key]; },
    async listTelegram() { return { targets: [], bot: "SyncCamFixtureBot" }; },
    async createPairingCode() { return { code: "K7Q4-XM92", expires_at: new Date(Date.now() + 15 * 60_000).toISOString() }; },
    // ?wa=plan: not in the plan, ?wa=off: switched off, ?wa=none: server has no WhatsApp.
    async listWhatsApp() {
      if (whatsApp === "none") throw new Error("WhatsApp alerts are not configured.");
      return {
        targets: [{ id: "wa-1", site_id: site.id, number: "+9198•••••210", profile_name: "Ravi", min_severity: "medium", muted: false }],
        number: "919000000000", included: whatsApp !== "plan", on: whatsApp !== "off",
      };
    },
    async createWhatsAppLink() { return { code: "ABCD2345", number: "919000000000", expires_at: new Date(Date.now() + 15 * 60_000).toISOString() }; },
    async deleteWhatsApp(id: string) { setLog((current) => [...current, `delete whatsapp ${id}`]); },
    async restartSiteBox(siteId: string) {
      setLog((current) => [...current, `restart ${siteId}`]);
      await new Promise((resolve) => setTimeout(resolve, 800));
      if (mode === "old") throw new Error(restartFailure("unknown setup task 'restart'"));
    },
  }) as unknown as SyncamApi, []);
  const workspace: WorkspaceData = {
    api, sites: [site], site, cameras, zones: [], names: { cameras: {}, zones: {} },
    loading: false, error: "", errorCode: "", reload: () => {},
  };
  return <>
    <aside style={{ padding: 16 }}>
      <strong>Synthetic site box fixture ({mode}) — no live API requests</strong>
      <p role="status">Toast: {toast || "none"}</p>
      <ol>{log.map((entry, index) => <li key={index}><code>{entry}</code></li>)}</ol>
    </aside>
    <SiteSettings workspace={workspace} onNotify={setToast} />
  </>;
}

createRoot(document.getElementById("root")!).render(<StrictMode><Fixture /></StrictMode>);
