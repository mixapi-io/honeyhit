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

async function api(path, body, method = body ? "PUT" : "GET") {
  const response = await fetch("/console/api/v1/" + path, {
    method,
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
  const controls = document.querySelectorAll("button:enabled:not(#logout)");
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

async function loadList(start) {
  const params = new URLSearchParams({ limit, offset: start, namespace: $("#namespace").value, kind: $("#kind").value, q: $("#query").value.trim() });
  const data = await api("baits?" + params);
  offset = start;
  $("#rows").replaceChildren();
  for (const bait of data.baits) {
    const row = $("#rows").insertRow();
    const values = [bait.bait_id, data.namespace, labels[bait.kind], dates.format(new Date(bait.created_at)),
      bait.hit_count, bait.last_hit_at ? dates.format(new Date(bait.last_hit_at)) : "—"];
    values.forEach((value, i) => {
      const cell = row.insertCell();
      cell.dataset.label = i === 0 ? "bait_id" : $("thead tr").cells[i].textContent;
      cell.textContent = value;
    });
  }
  $("#empty").hidden = data.baits.length > 0;
  $("#empty").textContent = params.get("q") || params.get("kind") ? "没有匹配的诱饵" : "暂无已登记的诱饵";
  $("#page").textContent = "第 " + (1 + offset / limit) + " 页 · " + data.baits.length + " 条";
  $("#next").dataset.more = String(data.has_more);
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

async function changeToken(item, revoke) {
  if (item.token_set && !confirm("确认" + (revoke ? "撤销" : "更换") + "「" + item.label + "」的业务令牌？旧业务令牌将立即失效。")) return;
  hideIssued();
  const data = await api("namespaces/" + item.namespace + "/token", undefined, revoke ? "DELETE" : "POST");
  if (revoke) notice("业务令牌已撤销");
  else showIssued(item.namespace, data.token);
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
      add("撤销令牌", () => changeToken(item, true));
    }
    add(item.token_set ? "更换令牌" : "生成令牌", () => changeToken(item, false));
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
    await api("namespaces/" + id, { label: $("#ns-label").value });
    editNamespace();
    await loadNamespaces();
    notice("业务已保存");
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
