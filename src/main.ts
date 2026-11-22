// BirdNet 前端：聊天界面（PC 与 Android 共用，响应式布局）。
import jsQR from "jsqr";
import {
  Sys,
  Conn,
  Contacts,
  Chat,
  events,
  type ContactInfo,
  type Msg,
  type SysInfo,
} from "./mygo";

// ---- 状态 ----
let info: SysInfo | null = null;
let contacts: ContactInfo[] = [];
let current: string | null = null; // 当前聊天的联系人指纹
const names = new Map<string, string>(); // fp -> 显示名

// ---- 工具 ----
const $ = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;

function toast(text: string, ms = 2600) {
  const el = $("toast");
  el.textContent = text;
  el.classList.remove("hidden");
  clearTimeout((toast as any)._t);
  (toast as any)._t = setTimeout(() => el.classList.add("hidden"), ms);
}

function fmtSize(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1048576) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1073741824) return `${(n / 1048576).toFixed(1)} MB`;
  return `${(n / 1073741824).toFixed(2)} GB`;
}

function fmtTime(at: string): string {
  const d = new Date(at);
  if (isNaN(d.getTime())) return "";
  return d.toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit" });
}

function displayName(c: { fp: string; name: string }): string {
  return c.name || `好友 ${c.fp.slice(0, 6)}`;
}

async function errToast(p: Promise<unknown>) {
  try {
    await p;
  } catch (e) {
    toast(e instanceof Error ? e.message : String(e));
  }
}

// ---- 联系人 ----
async function loadContacts() {
  contacts = await Contacts.list();
  contacts.forEach((c) => names.set(c.fp, displayName(c)));
  renderContacts();
}

function renderContacts() {
  const list = $("contact-list");
  list.innerHTML = "";
  for (const c of contacts) {
    const div = document.createElement("div");
    div.className = "contact" + (c.fp === current ? " active" : "");
    const avatar = document.createElement("div");
    avatar.className = "avatar";
    avatar.textContent = displayName(c).slice(0, 1);
    const name = document.createElement("div");
    name.className = "c-name";
    name.textContent = displayName(c);
    const dot = document.createElement("span");
    dot.className = "dot" + (c.online ? " on" : "");
    dot.title = c.online ? "在线" : "离线";
    div.append(avatar, name, dot);
    div.onclick = () => openChat(c.fp);
    list.append(div);
  }
  // 联系人昵称缓存更新
  contacts.forEach((c) => names.set(c.fp, displayName(c)));
}

// ---- 聊天 ----
function renderMsg(m: Msg): HTMLElement {
  const wrap = document.createElement("div");
  wrap.className = `msg ${m.dir} ${m.kind}`;
  const bubble = document.createElement("div");
  bubble.className = "bubble";
  if (m.kind === "text") {
    bubble.textContent = m.text || "";
  } else {
    const icon = document.createElement("div");
    icon.className = "file-emoji";
    icon.textContent = "📦";
    const fn = document.createElement("div");
    fn.textContent = `📄 ${m.name || "文件"}（${fmtSize(m.size || 0)}）`;
    bubble.append(icon, fn);
    if (m.dir === "in" && m.path) {
      const p = document.createElement("div");
      p.className = "meta";
      p.textContent = `已保存到 ${m.path}`;
      bubble.append(p);
    }
  }
  const meta = document.createElement("div");
  meta.className = "meta";
  meta.textContent = fmtTime(m.at);
  wrap.append(bubble, meta);
  return wrap;
}

async function openChat(fp: string) {
  current = fp;
  document.body.classList.add("in-chat");
  $("chat-pane").classList.remove("empty");
  $("peer-name").textContent = names.get(fp) || fp.slice(0, 12);
  const online = contacts.find((c) => c.fp === fp)?.online;
  $("peer-status").textContent = online ? "在线（TLS 加密）" : "离线";
  $("peer-fp").textContent = `指纹：${fp}`;
  ($("in-peer-name") as HTMLInputElement).value = names.get(fp) || "";

  const msgs = $("messages");
  msgs.innerHTML = "";
  try {
    const history = await Contacts.history(fp, 200);
    history.forEach((m) => msgs.append(renderMsg(m)));
  } catch (e) {
    toast(String(e));
  }
  msgs.scrollTop = msgs.scrollHeight;
  renderContacts();
}

function appendMsg(fp: string, m: Msg) {
  if (fp === current) {
    const msgs = $("messages");
    msgs.append(renderMsg(m));
    msgs.scrollTop = msgs.scrollHeight;
  }
}

// ---- 发送 ----
async function sendText() {
  const input = $("input") as HTMLTextAreaElement;
  const text = input.value.trim();
  if (!text || !current) return;
  input.value = "";
  input.style.height = "auto";
  await errToast(Chat.sendText(current, text));
}

async function sendFile() {
  if (!current) return;
  const path = await Chat.pickFile();
  if (!path) return;
  toast("开始发送文件…");
  await errToast(Chat.sendFile(current, path));
}

// ---- 扫码 ----
let scanning = false;
let stream: MediaStream | null = null;

async function startScan() {
  const video = $("scan-video") as HTMLVideoElement;
  $("scan-err").textContent = "";
  try {
    stream = await navigator.mediaDevices.getUserMedia({
      video: { facingMode: "environment" },
      audio: false,
    });
    video.srcObject = stream;
    await video.play();
    scanning = true;
    scanLoop();
  } catch (e) {
    $("scan-err").textContent = "无法打开相机：" + (e instanceof Error ? e.message : e);
  }
}

function stopScan() {
  scanning = false;
  stream?.getTracks().forEach((t) => t.stop());
  stream = null;
}

async function scanLoop() {
  const video = $("scan-video") as HTMLVideoElement;
  const canvas = $("scan-canvas") as HTMLCanvasElement;
  const ctx = canvas.getContext("2d", { willReadFrequently: true });
  while (scanning) {
    if (video.readyState >= 2 && ctx) {
      canvas.width = video.videoWidth;
      canvas.height = video.videoHeight;
      ctx.drawImage(video, 0, 0);
      const img = ctx.getImageData(0, 0, canvas.width, canvas.height);
      const code = jsQR(img.data, img.width, img.height, { inversionAttempts: "dontInvert" });
      if (code?.data) {
        const parsed = parseQR(code.data);
        if (parsed) {
          stopScan();
          closeModal("modal-add");
          await connectTo(parsed.addr, parsed.fp);
        } else {
          $("scan-err").textContent = "识别到二维码，但不是 BirdNet 的连接码";
          await new Promise((r) => setTimeout(r, 800));
        }
        continue;
      }
    }
    await new Promise((r) => setTimeout(r, 150));
  }
}

function parseQR(text: string): { addr: string; fp: string; name?: string } | null {
  const m = text.match(/^birdnet:\/\/([\d.]+):(\d+)\/([0-9a-f]{64})(?:\/(.*))?$/i);
  if (!m) return null;
  return { addr: `${m[1]}:${m[2]}`, fp: m[3].toLowerCase(), name: decodeURIComponent(m[4] || "") };
}

async function connectTo(addr: string, fp: string) {
  toast(`正在连接 ${addr} …`);
  try {
    const c = await Conn.connect(addr, fp);
    names.set(c.fp, c.name);
    await loadContacts();
    await openChat(c.fp);
    toast(`已连接 ${c.name}（加密通道已建立）`);
  } catch (e) {
    toast(e instanceof Error ? e.message : String(e), 5000);
  }
}

// ---- 弹窗 ----
function openModal(id: string) {
  $(id).classList.remove("hidden");
}

function closeModal(id: string) {
  $(id).classList.add("hidden");
  if (id === "modal-add") stopScan();
  if (id === "modal-qr") ($("qr-img") as HTMLImageElement).src = "";
}

function closeAll() {
  document.querySelectorAll(".modal").forEach((m) => closeModal(m.id));
}

// ---- 初始化 ----
async function init() {
  info = await Sys.info();
  const mobile = info.platform === "android" || window.innerWidth < 640;
  if (mobile) document.body.classList.add("mobile");

  $("me-name").textContent = info.name;
  $("me-status").textContent =
    info.port > 0 ? `服务中 · 端口 ${info.port}` : "服务已停止";
  $("me-avatar").textContent = info.name.slice(0, 1);
  $("listen-info").textContent =
    info.port > 0 ? `监听 :${info.port} · ${info.ips[0] || "无网络"}` : "未监听";
  ($("in-nick") as HTMLInputElement).value = info.name;
  ($("in-port") as HTMLInputElement).value =
    ($("in-port") as HTMLInputElement).value || String(info.port || 27950);
  $("fp-text").textContent = `我的指纹：${info.fingerprint}`;
  $("basedir-text").textContent = `数据目录：${info.baseDir}`;

  await loadContacts();

  // ---- 事件订阅 ----
  events.pairRequest.on((req) => {
    $("req-text").textContent = `${req.name || "陌生设备"}（${req.addr}）请求与你建立加密会话`;
    $("req-fp").textContent = `指纹：${req.fp}`;
    const modal = $("modal-request");
    modal.classList.remove("hidden");
    const allow = $("btn-allow");
    const deny = $("btn-deny");
    allow.onclick = () => {
      modal.classList.add("hidden");
      errToast(Conn.respond(req.id, true));
    };
    deny.onclick = () => {
      modal.classList.add("hidden");
      errToast(Conn.respond(req.id, false));
    };
  });

  events.connState.on((st) => {
    names.set(st.fp, st.name || names.get(st.fp) || "");
    const c = contacts.find((x) => x.fp === st.fp);
    if (c) c.online = st.online;
    renderContacts();
    if (st.fp === current) {
      $("peer-status").textContent = st.online ? "在线（TLS 加密）" : "离线";
    }
  });

  events.chatMsg.on(({ fp, msg }) => {
    appendMsg(fp, msg);
    // 收到新消息时刷新联系人（新的联系人自动出现）
    if (!contacts.find((c) => c.fp === fp)) loadContacts();
  });

  events.fileProgress.on((p) => {
    if (p.fp !== current) return;
    const bar = $("progress-bar");
    if (p.done) {
      bar.classList.add("hidden");
      bar.style.width = "0";
      return;
    }
    bar.classList.remove("hidden");
    bar.style.width = `${Math.min(100, (p.sent / Math.max(1, p.total)) * 100)}%`;
  });

  // ---- 绑定控件 ----
  $("btn-add").onclick = () => {
    openModal("modal-add");
    switchTab("scan");
    startScan();
  };
  $("btn-qr").onclick = async () => {
    try {
      const qr = await Sys.myQR();
      ($("qr-img") as HTMLImageElement).src = qr;
      const port = info?.port || 0;
      const ip = info?.ips?.[0];
      $("qr-addr").textContent = ip ? `${ip}:${port}` : "未找到局域网 IP";
      openModal("modal-qr");
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e));
    }
  };
  $("btn-settings").onclick = () => openModal("modal-settings");

  document.querySelectorAll<HTMLButtonElement>(".modal-close").forEach((b) => {
    b.onclick = () => closeAll();
  });
  // 点击遮罩关闭
  document.querySelectorAll(".modal").forEach((m) => {
    m.addEventListener("click", (e) => {
      if (e.target === m) closeModal(m.id);
    });
  });

  // 添加好友的标签页
  document.querySelectorAll<HTMLButtonElement>(".tab").forEach((tab) => {
    tab.onclick = () => switchTab(tab.dataset.tab!);
  });
  $("btn-connect").onclick = async () => {
    const addr = ($("in-addr") as HTMLInputElement).value.trim();
    const fp = ($("in-fp") as HTMLInputElement).value.trim().toLowerCase();
    $("manual-err").textContent = "";
    if (!addr) {
      $("manual-err").textContent = "请输入对方的 ip:端口";
      return;
    }
    if (fp && !/^[0-9a-f]{64}$/.test(fp)) {
      $("manual-err").textContent = "指纹格式不对（应为 64 位十六进制）";
      return;
    }
    closeModal("modal-add");
    await connectTo(addr, fp);
  };

  // 聊天输入
  const input = $("input") as HTMLTextAreaElement;
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      sendText();
    }
  });
  input.addEventListener("input", () => {
    input.style.height = "auto";
    input.style.height = Math.min(120, input.scrollHeight) + "px";
  });
  $("btn-send").onclick = sendText;
  $("btn-file").onclick = sendFile;
  $("btn-back").onclick = () => {
    document.body.classList.remove("in-chat");
    current = null;
    $("chat-pane").classList.add("empty");
    renderContacts();
  };

  // 联系人菜单
  $("btn-peer-menu").onclick = () => openModal("modal-peer");
  $("btn-clear-history").onclick = async () => {
    if (!current) return;
    await errToast(Contacts.clearHistory(current));
    closeModal("modal-peer");
    openChat(current);
  };
  $("btn-del-contact").onclick = async () => {
    if (!current) return;
    await errToast(Contacts.remove(current));
    closeModal("modal-peer");
    document.body.classList.remove("in-chat");
    current = null;
    $("chat-pane").classList.add("empty");
    loadContacts();
  };
  $("btn-save-peer-name").onclick = async () => {
    if (!current) return;
    await errToast(Contacts.rename(current, ($("in-peer-name") as HTMLInputElement).value));
    closeModal("modal-peer");
    await loadContacts();
    openChat(current);
  };

  // 设置
  $("btn-save-settings").onclick = async () => {
    const nick = ($("in-nick") as HTMLInputElement).value.trim();
    const port = parseInt(($("in-port") as HTMLInputElement).value, 10);
    if (nick) await errToast(Sys.setDisplayName(nick));
    if (!isNaN(port) && port !== info?.port) {
      await errToast(Sys.stopListen());
      await errToast(Sys.startListen(port));
    }
    info = await Sys.info();
    $("me-name").textContent = info.name;
    $("me-status").textContent = info.port > 0 ? `服务中 · 端口 ${info.port}` : "服务已停止";
    $("listen-info").textContent = info.port > 0 ? `监听 :${info.port}` : "未监听";
    closeModal("modal-settings");
    toast("已保存");
  };
  $("btn-toggle-listen").onclick = async () => {
    if ((info?.port || 0) > 0) {
      await errToast(Sys.stopListen());
      $("btn-toggle-listen").textContent = "开启服务";
    } else {
      const port = parseInt(($("in-port") as HTMLInputElement).value, 10) || 0;
      await errToast(Sys.startListen(port));
      $("btn-toggle-listen").textContent = "停止服务";
    }
    info = await Sys.info();
    $("me-status").textContent = info.port > 0 ? `服务中 · 端口 ${info.port}` : "服务已停止";
  };

  // Escape 关闭弹窗
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") closeAll();
  });
}

function switchTab(name: string) {
  document.querySelectorAll<HTMLButtonElement>(".tab").forEach((t) => {
    t.classList.toggle("active", t.dataset.tab === name);
  });
  $("tab-scan").classList.toggle("hidden", name !== "scan");
  $("tab-manual").classList.toggle("hidden", name !== "manual");
  if (name === "scan") startScan();
  else stopScan();
}

init().catch((e) => {
  document.body.innerHTML = `<div style="padding:40px;font-family:sans-serif">初始化失败：${e}</div>`;
});
