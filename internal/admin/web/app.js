"use strict";
const $ = selector => document.querySelector(selector);
const names = ["http", "ssh"];
const labels = { api_key: "API Key", url_token: "URL 令牌", ssh_password: "SSH 密码" };
const dates = new Intl.DateTimeFormat("zh-CN", { dateStyle: "medium", timeStyle: "medium", hour12: false });
const limit = 25;
let settings, page = "services", offset = 0, timer;
let busy = false;

function notice(message) {
  clearTimeout(timer);
  $("#toast").textContent = message;
  $("#toast").hidden = false;
  timer = setTimeout(() => $("#toast").hidden = true, 2800);
}

async function logout() {
  hideIssued();
  try {
    const response = await fetch("/console/logout", {
      method: "POST", headers: { "X-HoneyHit-Console": "1" }, redirect: "error"
    });
    if (!response.ok) throw new Error();
    location.replace("/");
  } catch {
    notice("退出失败，请检查网络后重试。");
  }
}

async function api(path, body, method = body ? "PUT" : "GET", signal) {
  const response = await fetch("/console/api/v1/" + path, {
    method, signal,
    headers: { "X-HoneyHit-Console": "1", "Content-Type": "application/json" },
    body: JSON.stringify(body),
    redirect: "error"
  });
  if (response.status === 401) {
    location.replace("/");
    throw new Error("登录已过期，请重新登录。");
  }
  const result = await response.json();
  if (!response.ok) throw new Error(result.error?.message || "操作失败，请重试。");
  return result;
}

async function run(action, error = $("#problem")) {
  if (busy) return;
  busy = true;
  error.textContent = "";
  const controls = document.querySelectorAll("#app button:enabled:not(#logout), #filters select:enabled");
  controls.forEach(b => b.disabled = true);
  try {
    await action();
  } catch (e) {
    error.textContent = e instanceof TypeError ? "无法访问管理接口，请检查网络连接。" : e.message;
  } finally {
    busy = false;
    controls.forEach(b => b.disabled = false);
    $("#prev").disabled = offset === 0;
    $("#next").disabled = $("#next").dataset.more !== "true";
  }
}

function lines(field) {
  return field.value.split(/[\n,，]/).map(x => x.trim()).filter(Boolean);
}

function renderService(name) {
  const form = $("#" + name), svc = settings[name];
  const fields = form.elements;
  const pos = svc.listen.lastIndexOf(":");
  fields.host.value = svc.listen.slice(0, pos).replace(/^\[|\]$/g, "");
  fields.port.value = svc.listen.slice(pos + 1);
  fields.hosts.value = (svc.advertised_hosts || []).join("\n");
  if (name === "http") fields.proxies.value = (svc.real_ip_from || []).join("\n");
  const badge = form.querySelector(".badge");
  badge.className = "badge " + (svc.running ? "running" : svc.error ? "failed" : "");
  badge.textContent = svc.running ? "运行中" : svc.error ? "启动失败" : "已停止";
  form.querySelector(".error").textContent = svc.error || "";
  form.querySelector('[value="start"]').hidden = svc.running;
  form.querySelector('[value="stop"]').hidden = !svc.enabled;
  form.querySelector('[value="save"]').hidden = svc.enabled && !svc.running;
  $("#active").textContent = names.filter(n => settings[n].running).length + " / " + names.length;
}

function createService(name) {
  const form = $("#card").content.firstElementChild.cloneNode(true);
  form.id = name;
  const web = name === "http";
  form.querySelector(web ? ".ssh" : ".web").remove();
  form.querySelector("use").setAttribute("href", web ? "#globe" : "#terminal");
  form.querySelector("h2 span").textContent = name.toUpperCase() + " 诱饵";
  form.elements.hosts.placeholder = web ? "api.example.com" : "ssh.example.com";
  form.onsubmit = event => {
    event.preventDefault();
    const action = event.submitter?.value || "save";
    run(async () => {
      const fields = form.elements;
      const previous = settings[name];
      const stop = action === "stop";
      const host = fields.host.value.trim().replace(/^\[|\]$/g, "");
      const listen = (host.includes(":") ? "[" + host + "]" : host) + ":" + fields.port.value;
      const body = {
        enabled: !stop && (action === "start" || previous.enabled),
        listen: stop ? previous.listen : listen,
        advertised_hosts: stop ? previous.advertised_hosts : lines(fields.hosts)
      };
      if (web) body.real_ip_from = stop ? previous.real_ip_from : lines(fields.proxies);
      settings[name] = await api("settings/services/" + name, body);
      renderService(name);
      notice(name.toUpperCase() + (stop ? " 已停止" : action === "start" ? " 已启动" : " 配置已保存"));
    }, form.querySelector(".error"));
  };
  $("#cards").append(form);
}

async function loadSettings() {
  settings = await api("settings");
  $("#allow").value = settings.allow.join("\n");
  names.forEach(renderService);
  $("#access .error").textContent = "";
}

function dialogButton(className, text, label, open) {
  const button = document.createElement("button");
  button.className = className;
  button.textContent = text;
  button.setAttribute("aria-label", label);
  button.setAttribute("aria-haspopup", "dialog");
  button.onclick = open;
  return button;
}

async function loadList(start) {
  const params = new URLSearchParams({
    limit, offset: start, namespace: $("#namespace").value, kind: $("#kind").value,
    has_hits: $("#has-hits").value, q: $("#query").value.trim()
  });
  const data = await api("baits?" + params);
  offset = start;
  $("#rows").replaceChildren();
  for (const bait of data.baits) {
    const row = $("#rows").insertRow();
    const id = dialogButton("bait-link", bait.bait_id, `查看诱饵 ${bait.bait_id} 的详情`,
      () => showBait(data.namespace, bait));
    const count = bait.hit_count > 0 ? dialogButton("hit-count", bait.hit_count,
      `查看 ${bait.bait_id} 的 ${bait.hit_count} 次命中记录`, () => showHits(data.namespace, bait)) : "0";
    const values = [id, data.namespace, labels[bait.kind], dates.format(new Date(bait.created_at)),
      count, bait.last_hit_at ? dates.format(new Date(bait.last_hit_at)) : "—", bait.last_hit_ip || "—"];
    values.forEach((value, i) => {
      const cell = row.insertCell();
      cell.dataset.label = i === 0 ? "bait_id" : $("thead tr").cells[i].textContent;
      cell.append(value);
    });
  }
  $("#empty").hidden = data.baits.length > 0;
  $("#empty").textContent = params.get("q") || params.get("kind") || params.get("has_hits") ? "没有匹配的诱饵" : "暂无已登记的诱饵";
  $("#page").textContent = "第 " + (1 + offset / limit) + " 页 · " + data.baits.length + " 条";
  $("#next").dataset.more = String(data.has_more);
}

function showBait(namespace, bait) {
  const dialog = $("#bait-dialog"), toggle = $("#bait-toggle"), value = $("#bait-value");
  const error = $("#bait-error");
  $("#bait-id").textContent = bait.bait_id;
  $("#bait-namespace").textContent = namespace;
  $("#bait-kind").textContent = labels[bait.kind];
  $("#bait-created").textContent = dates.format(new Date(bait.created_at));
  $("#bait-count").textContent = bait.hit_count;
  $("#bait-last").textContent = bait.last_hit_at ? dates.format(new Date(bait.last_hit_at)) : "—";
  $("#bait-ip").textContent = bait.last_hit_ip || "—";
  $("#bait-value-label").textContent = labels[bait.kind] + "（诱饵值）";

  let request;
  function hideValue() {
    request?.abort();
    request = null;
    value.textContent = "••••••••";
    toggle.textContent = "显示";
    toggle.disabled = false;
    error.textContent = "";
  }
  toggle.onclick = async () => {
    if (request) return hideValue();
    const controller = new AbortController();
    request = controller;
    error.textContent = "";
    toggle.disabled = true;
    toggle.textContent = "加载中…";
    try {
      const path = `baits/${encodeURIComponent(bait.bait_id)}/reveal?${new URLSearchParams({ namespace })}`;
      const data = await api(path, undefined, "POST", controller.signal);
      if (controller.signal.aborted || !dialog.open) return;
      value.textContent = data.value;
      toggle.textContent = "隐藏";
      toggle.disabled = false;
    } catch (e) {
      if (controller.signal.aborted) return;
      hideValue();
      error.textContent = e instanceof TypeError ? "无法加载诱饵值，请重试。" : e.message;
    }
  };
  $("#bait-close").onclick = () => dialog.close();
  dialog.onclose = () => {
    hideValue();
    document.removeEventListener("visibilitychange", hideValue);
  };
  hideValue();
  document.addEventListener("visibilitychange", hideValue);
  dialog.showModal();
}

function hitRecord(hit) {
  const record = $("#hit-record").content.firstElementChild.cloneNode(true);
  const time = record.querySelector("time");
  time.dateTime = hit.observed_at;
  const observed = new Date(hit.observed_at);
  time.textContent = dates.format(observed) + "." + String(observed.getMilliseconds()).padStart(3, "0");
  const ip = hit.source_ip || "—";
  const host = ip.includes(":") ? "[" + ip + "]" : ip;
  record.querySelector(".hit-source").textContent = hit.source_port ? host + ":" + hit.source_port : ip;
  record.querySelector(".hit-channel").textContent = hit.channel.toUpperCase();
  const fields = record.querySelector("dl");
  function add(label, value) {
    if (value == null || value === "") return;
    const name = document.createElement("dt"), detail = document.createElement("dd");
    name.textContent = label;
    detail.textContent = value;
    fields.append(name, detail);
  }
  add("命中编号", hit.hit_id);
  add("来源 IP", ip);
  add("来源端口", hit.source_port || "—");
  if (hit.ssh) {
    add("用户名", hit.ssh.username);
    add("客户端版本", hit.ssh.client_version);
    add("连接内尝试", `第 ${hit.ssh.attempt_in_conn} 次`);
  }
  if (hit.http) {
    const h = hit.http;
    add("命中位置", h.matched_in);
    add("请求方法", h.method);
    add("主机", h.host);
    add("路径", h.path);
    add("查询参数", h.query);
    add("User-Agent", h.user_agent);
    add("请求头", Object.entries(h.headers || {}).map(([k, v]) => k + ": " + v).join("\n"));
    if (h.method) add("正文大小", h.body_size + " 字节");
    add("正文 SHA-256", h.body_sha256);
    add("正文预览", h.body_preview);
  }
  return record;
}

function showHits(namespace, bait) {
  const dialog = $("#hit-dialog"), list = $("#hit-list"), status = $("#hit-page");
  const prev = $("#hit-prev"), next = $("#hit-next"), retry = $("#hit-retry");
  const controller = new AbortController();
  const cursors = [0];
  $("#hit-bait").textContent = [namespace, labels[bait.kind], bait.bait_id].join(" · ");
  $("#hit-close").onclick = () => dialog.close();
  dialog.onclose = () => {
    controller.abort();
    list.replaceChildren();
  };
  dialog.showModal();

  async function load(index) {
    prev.disabled = next.disabled = true;
    retry.hidden = true;
    $("#hit-error").textContent = "";
    status.textContent = "正在加载…";
    const params = new URLSearchParams({ namespace, limit, before: cursors[index] });
    try {
      const data = await api(`baits/${encodeURIComponent(bait.bait_id)}/hits?${params}`, undefined, "GET", controller.signal);
      if (controller.signal.aborted) return;
      list.replaceChildren(...data.hits.map(hitRecord));
      list.scrollTop = 0;
      status.textContent = data.hits.length ? `第 ${index + 1} 页 · ${data.hits.length} 条` : "暂无命中记录";
      if (data.has_more) cursors[index + 1] = data.hits.at(-1).hit_id;
      prev.disabled = index === 0;
      next.disabled = !data.has_more;
      prev.onclick = () => load(index - 1);
      next.onclick = () => load(index + 1);
    } catch (e) {
      if (controller.signal.aborted) return;
      status.textContent = "";
      $("#hit-error").textContent = e instanceof TypeError ? "无法加载命中记录，请重试。" : e.message;
      retry.hidden = false;
      retry.onclick = () => load(index);
    }
  }
  load(0);
}

async function refresh() {
  if (page === "business") return loadNamespaces();
  if (page === "registry") {
    const selected = $("#namespace").value;
    const { namespaces } = await api("namespaces");
    $("#namespace").replaceChildren(...namespaces.map(n => new Option(n.label + " · " + n.namespace, n.namespace, false, n.namespace === selected)));
    return loadList(offset);
  }
  if (page === "security") return loadSettings();
  const [info, { namespaces }] = await Promise.all([api("info"), api("namespaces"), loadSettings()]);
  $("#instance").textContent = "实例 " + info.instance_id;
  $("#version").textContent = "HoneyHit v" + info.version;
  $("#total").textContent = namespaces.reduce((sum, n) => sum + n.baits_total, 0).toLocaleString();
  $("#hits").textContent = namespaces.reduce((sum, n) => sum + n.hits_total, 0).toLocaleString();
}

function selectPage(button) {
  $("#toast").hidden = true;
  hideIssued();
  page = button.dataset.page;
  for (const tab of document.querySelectorAll("nav button")) {
    const selected = tab === button;
    $("#" + tab.dataset.page).hidden = !selected;
    if (selected) tab.setAttribute("aria-current", "page");
    else tab.removeAttribute("aria-current");
  }
  $("#title").textContent = button.textContent;
}

names.forEach(createService);
selectPage($("nav button"));
for (const tab of document.querySelectorAll("nav button")) {
  tab.onclick = () => run(async () => {
    selectPage(tab);
    await refresh();
  });
}
$("#refresh").onclick = () => run(refresh);
$("#logout").onclick = logout;
$("#filters").onsubmit = event => {
  event.preventDefault();
  run(() => loadList(0));
};
$("#kind").onchange = () => run(() => loadList(0));
$("#has-hits").onchange = () => run(() => loadList(0));
$("#prev").onclick = () => run(() => loadList(offset - limit));
$("#next").onclick = () => run(() => loadList(offset + limit));
$("#access").onsubmit = event => {
  event.preventDefault();
  run(async () => {
    const data = await api("settings/allow", { allow: lines($("#allow")) });
    $("#allow").value = data.allow.join("\n");
    notice("来源白名单已更新");
  }, $("#access .error"));
};
$("#rotate").onsubmit = event => {
  event.preventDefault();
  run(async () => {
    const replacement = $("#replacement").value;
    if (replacement !== $("#repeat").value) throw new Error("两次输入的令牌不一致。");
    await api("settings/token", { token: replacement });
    $("#rotate").reset();
    notice("令牌已更新，请同步更新客户端");
  }, $("#rotate .error"));
};

function hideIssued() {
  $("#issued-token").value = "";
  $("#issued-name").textContent = "";
  $("#issued").hidden = true;
}

function showIssued(namespace, token) {
  $("#issued-name").textContent = namespace;
  $("#issued").hidden = false;
  $("#issued-token").value = token;
  $("#issued-token").select();
}

async function copyToken(namespace, token) {
  if (!token) {
    hideIssued();
    const data = await api("namespaces/" + namespace + "/token/copy", undefined, "POST");
    token = data.token;
  }
  if (!token) throw new Error("当前没有可复制的令牌，请刷新业务列表。");
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(token);
      notice("已复制 " + namespace + " 的令牌");
      return;
    } catch {
      // HTTP consoles and restrictive clipboard policies need a selection.
    }
  }
  const field = $("#issued-token");
  const hidden = $("#issued").hidden;
  showIssued(namespace, token);
  field.focus();
  field.select();
  let copied = false;
  try {
    copied = document.execCommand("copy");
  } catch {
    // Keep the selected field available for manual copying.
  }
  if (copied && hidden) hideIssued();
  notice(copied ? "已复制 " + namespace + " 的令牌" : "自动复制失败，已选中令牌，请手动复制。");
}

function editNamespace(item) {
  $("#ns-id").readOnly = Boolean(item);
  $("#ns-id").value = item?.namespace || "";
  $("#ns-label").value = item?.label || "";
  $("#ns-cancel").hidden = !item;
  $("#namespace-form h2").textContent = item ? "编辑业务" : "新增业务";
  if (item) $("#ns-label").focus();
}

async function changeToken(item) {
  if (item.token_set && !confirm("确认更换「" + item.label + "」的业务令牌？旧业务令牌将立即失效。")) return;
  hideIssued();
  const data = await api("namespaces/" + item.namespace + "/token", undefined, "POST");
  showIssued(item.namespace, data.token);
  await loadNamespaces();
}

async function deleteNamespace(item) {
  if (!confirm(`确认删除业务「${item.label} · ${item.namespace}」？业务令牌将立即失效，删除后无法恢复。`)) return;
  await api("namespaces/" + item.namespace, undefined, "DELETE");
  if ($("#issued-name").textContent === item.namespace) hideIssued();
  if ($("#ns-id").readOnly && $("#ns-id").value === item.namespace) editNamespace();
  notice("业务已删除");
  await loadNamespaces();
}

async function loadNamespaces() {
  const { namespaces } = await api("namespaces");
  $("#ns-cards").replaceChildren(...namespaces.map(item => {
    const card = document.createElement("article");
    card.className = "panel card";
    const title = document.createElement("h2");
    title.textContent = item.label + " · " + item.namespace;
    const summary = document.createElement("p");
    summary.textContent = item.baits_total + " 条诱饵 · " + item.hits_total + " 次命中 · " + (item.token_set ? "已配置业务令牌" : "未配置业务令牌");
    card.append(title, summary);
    const actions = document.createElement("div");
    actions.className = "actions";
    function add(label, action) {
      const button = document.createElement("button");
      button.textContent = label;
      button.onclick = () => run(action);
      actions.append(button);
      return button;
    }
    add("编辑", () => editNamespace(item));
    if (item.token_set) {
      const copy = add("复制令牌", () => copyToken(item.namespace));
      if (!item.token_copyable) {
        copy.disabled = true;
        const hint = document.createElement("p");
        hint.textContent = "旧令牌仅保存摘要，仍然有效。如需复制，请更换令牌并同步更新客户端。";
        card.append(hint);
      }
    }
    add(item.token_set ? "更换令牌" : "生成令牌", () => changeToken(item));
    const remove = add("删除", () => deleteNamespace(item));
    remove.className = "danger";
    if (item.namespace === "renwang" || item.baits_total || item.hits_total) {
      remove.disabled = true;
      remove.title = item.namespace === "renwang" ? "默认业务不能删除" : "已有诱饵或命中记录，不能删除";
    }
    card.append(actions);
    return card;
  }));
}

$("#namespace-form").onsubmit = event => {
  event.preventDefault();
  run(async () => {
    const id = $("#ns-id").value;
    if (!$("#ns-id").readOnly && (await api("namespaces")).namespaces.some(n => n.namespace === id)) {
      throw new Error("业务标识已存在，请选择编辑。");
    }
    const { token } = await api("namespaces/" + id, { label: $("#ns-label").value });
    editNamespace();
    hideIssued();
    if (token) showIssued(id, token);
    notice(token ? "业务已保存，已生成业务令牌" : "业务已保存");
    await loadNamespaces();
  });
};
$("#ns-cancel").onclick = () => editNamespace();
$("#copy-issued").onclick = () => run(() => copyToken($("#issued-name").textContent, $("#issued-token").value));
$("#dismiss").onclick = hideIssued;
$("#namespace").onchange = () => run(() => loadList(0));

window.addEventListener("pageshow", event => {
  if (event.persisted) location.reload();
});
run(refresh);
