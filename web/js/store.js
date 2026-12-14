export const store = {
  activeTab: "overview",
  systemSubTab: "netdns", // netdns | configfile | logs
  dirty: false,
  applying: false,
  probing: false,
  checkingConn: false,
  connectivity: null,
  token: (() => { try { return localStorage.getItem("daed_next_token") || ""; } catch { return ""; } })(),

  state: null,
  panelVersion: "v2.1.1",
  updateRepo: "",
  geoDataStatus: null,
  geoUpdating: false,
  configDae: "",
  stats: {
    running: false,
    coreInstalled: true,
    coreInstalling: false,
    coreInstallStep: "",
    mockMode: false,
    pid: 0,
    uptimeSeconds: 0,
    uploadBps: 0,
    downloadBps: 0,
    totalUpload: 0,
    totalDownload: 0,
    memoryMb: 0,
    activeConns: 0,
    configPath: "/etc/dae/config.dae",
  },
  doctor: null,
  logs: [],

  clients: [],
  clientsLoaded: false,
  clientWarning: "",
  clientFilter: { keyword: "", sort: "downloadBps", route: "all", scope: (() => {
    try { return localStorage.getItem("daestudio_client_scope") === "all" ? "all" : "routed"; } catch { return "routed"; }
  })() },
  clientTelemetry: "waiting",
  clientLogLevel: "",
  nodeFilter: {
    keyword: "",
    region: "ALL",
    protocol: "ALL",
    sortBy: "latency",
  },
  selectedGroupIdx: 0,
  logSource: "core",
  logsFetchedAt: null,
  logsFetchError: false,
  logLevelFilter: "ALL",
  logSearch: "",
};

const IF_MATCH_ENDPOINTS = new Set([
  "/api/v1/state",
  "/api/v1/clients/meta",
  "/api/v1/rulesets/save", "/api/v1/rulesets/update", "/api/v1/rulesets/delete",
  "/api/v1/auth/update",
  "/api/v1/core/update",
  "/api/v1/core/admin",
  "/api/v1/panel/repo",
  "/api/v1/panel/update",
  "/api/v1/geodata/config",
  "/api/v1/settings/reset",
  "/api/v1/service/action",
  "/api/v1/config/import",
  "/api/v1/snapshots",
  "/api/v1/snapshots/delete",
  "/api/v1/snapshots/restore",
  "/api/v1/subscriptions/parse",
  "/api/v1/nodes/import",
  "/api/v1/nodes/save",
]);

export async function apiFetch(path, options = {}) {
  const headers = {
    "Content-Type": "application/json",
    ...(options.headers || {}),
  };
  if (store.token) {
    headers["Authorization"] = `Bearer ${store.token}`;
  }
  const expectedRevision = store.state?.revision;
  if (options.method === "POST" && IF_MATCH_ENDPOINTS.has(path) && expectedRevision && !headers["If-Match"]) {
    headers["If-Match"] = expectedRevision;
  }
  const { timeoutMs = 15000, ...request } = options;
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    const resp = await fetch(path, { ...request, headers, signal: controller.signal });
    const rawText = await resp.text();
    let data = {};
    if (rawText) {
      try {
        data = JSON.parse(rawText);
      } catch (_) {
        throw new Error("服务返回非 JSON 响应 (HTTP " + resp.status + ")");
      }
    }
    if (resp.status === 401 && data.authEnabled) {
      const err = new Error("需要重新登录");
      err.unauthorized = true;
      throw err;
    }
    if (resp.status === 409) throw new Error(data.error || "配置版本冲突，请刷新后重试");
    const nextRevision = data.revision || data.state?.revision;
    // A probe or preview can observe a newer server revision without merging its configuration.
    if (options.method === "POST" && IF_MATCH_ENDPOINTS.has(path) && resp.ok && data.ok &&
        nextRevision && store.state && store.state.revision === expectedRevision) {
      store.state.revision = nextRevision;
    }
    if (!resp.ok && !data.error) throw new Error("服务返回 HTTP " + resp.status);
    return data;
  } catch (err) {
    if (controller.signal.aborted) throw new Error("等待响应超时，请刷新确认当前状态后再试");
    throw err;
  } finally {
    clearTimeout(timer);
  }
}

export function toast(message, type = "info") {
  const stack = document.getElementById("toast-stack");
  if (!stack) return;
  const el = document.createElement("div");
  el.className = `toast-msg ${type}`;
  el.textContent = message;
  el.addEventListener("click", () => el.remove());
  stack.appendChild(el);
  setTimeout(() => {
    el.style.opacity = "0";
    el.style.transform = "translateY(6px)";
    setTimeout(() => el.remove(), 220);
  }, type === "error" ? 9000 : 3400);
}

export function formatBytes(bytes) {
  const n = Number(bytes || 0);
  if (!Number.isFinite(n) || n <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  const idx = Math.min(units.length - 1, Math.max(0, Math.floor(Math.log(n) / Math.log(1024))));
  return (n / Math.pow(1024, idx)).toFixed(idx === 0 ? 0 : 2) + " " + units[idx];
}

export function formatSpeed(bps) {
  return formatBytes(bps) + "/s";
}

export function formatUptime(sec) {
  const s = Math.max(0, Number(sec || 0));
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  const r = s % 60;
  if (d > 0) return `${d}d ${h}h ${m}m`;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${r}s`;
  return `${r}s`;
}

export function regionLabel(region) {
  const map = {
    HK: "香港",
    TW: "台湾",
    JP: "日本",
    SG: "新加坡",
    US: "美国",
    KR: "韩国",
    DE: "德国",
    UK: "英国",
  };
  return map[(region || "").toUpperCase()] || "其他";
}

export function latencyTagHTML(ms) {
  if (ms === -1 || ms === undefined || ms === null) {
    return `<span class="tag mono">—</span>`;
  }
  if (ms === 0) {
    return `<span class="tag tag-err mono">超时</span>`;
  }
  if (ms < 120) {
    return `<span class="tag tag-ok mono">${ms} ms</span>`;
  }
  if (ms < 260) {
    return `<span class="tag tag-warn mono">${ms} ms</span>`;
  }
  return `<span class="tag tag-err mono">${ms} ms</span>`;
}

export function escapeHTML(str) {
  return String(str ?? "")
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

export function setStoredToken(token) {
  try {
    if (token) localStorage.setItem("daed_next_token", token);
    else localStorage.removeItem("daed_next_token");
  } catch (_) {}
}

export function safeExternalURL(raw) {
  const s = String(raw || "").trim();
  return /^https?:\/\//i.test(s) ? s : "";
}

export async function copyTextSafe(text) {
  const str = String(text ?? "");
  if (navigator.clipboard && window.isSecureContext) {
    try {
      await navigator.clipboard.writeText(str);
      return true;
    } catch (_) {}
  }
  try {
    const ta = document.createElement("textarea");
    ta.value = str;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    ta.style.pointerEvents = "none";
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand("copy");
    ta.remove();
    return ok;
  } catch (_) {
    return false;
  }
}

export function activeNodes(state = store.state) {
  const sources = new Map((state.subscriptions || []).filter((s) => s.enabled).map((s) => [s.id, s.tag]));
  return (state.nodes || []).filter((n) => n.enabled !== false && n.uri && (!n.subId || sources.has(n.subId)))
    .map((n) => n.subId ? { ...n, subTag: sources.get(n.subId) } : n);
}
