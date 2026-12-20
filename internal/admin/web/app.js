"use strict";
const $ = selector => document.querySelector(selector);
const names = ["http", "ssh"];
const labels = { api_key: "API Key", url_token: "URL 令牌", ssh_password: "SSH 密码" };
const dates = new Intl.DateTimeFormat("zh-CN", { dateStyle: "medium", timeStyle: "medium", hour12: false });
const limit = 25;
let token = "", settings, page = "services", offset = 0, timer;
let busy = false;

function notice(message) {
  clearTimeout(timer);
  $("#toast").textContent = message;
  $("#toast").hidden = false;
  timer = setTimeout(() => $("#toast").hidden = true, 2800);
}

function logout() {
  token = "";
  location.reload();
}

async function api(path, body) {
  const response = await fetch("/api/v1/" + path, {
    method: body ? "PUT" : "GET",
    headers: { Authorization: "Bearer " + token, "Content-Type": "application/json" },
    body: JSON.stringify(body),
    redirect: "error"
  });
  if (response.status === 401) {
    if (!$("#app").hidden) logout();
    throw new Error("管理令牌无效，请重新输入。");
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
    error.textContent = e instanceof TypeError ? "无法访问管理接口，请检查连接和令牌。" : e.message;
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
  const params = new URLSearchParams({ limit, offset: start, kind: $("#kind").value, q: $("#query").value.trim() });
  const data = await api("baits?" + params);
  offset = start;
  $("#rows").replaceChildren();
  for (const bait of data.baits) {
    const row = $("#rows").insertRow();
    const values = [bait.bait_id, labels[bait.kind], dates.format(new Date(bait.created_at)),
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
  if (page === "registry") return loadList(offset);
  if (page === "security") return loadSettings();
  const [info] = await Promise.all([api("info"), loadSettings()]);
  $("#instance").textContent = "实例 " + info.instance_id;
  $("#version").textContent = "HoneyHit v" + info.version;
  $("#total").textContent = info.counters.baits_total.toLocaleString();
  $("#hits").textContent = info.counters.hits_total.toLocaleString();
}

function selectPage(button) {
  $("#toast").hidden = true;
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
$("#signin").onsubmit = event => {
  event.preventDefault();
  run(async () => {
    token = $("#secret").value.trim();
    $("#secret").value = "";
    await refresh();
    $("#login").hidden = true;
    $("#app").hidden = false;
  }, $("#signin .error"));
};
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
    if (replacement === token) throw new Error("新令牌与当前令牌相同。");
    await api("settings/token", { token: replacement });
    token = replacement;
    $("#rotate").reset();
    notice("令牌已更新，请同步更新客户端");
  }, $("#rotate .error"));
};
