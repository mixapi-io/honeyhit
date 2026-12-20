"use strict";
const form = document.querySelector("#signin");
const error = form.querySelector(".error");
const submit = form.querySelector("button");
form.onsubmit = async event => {
  event.preventDefault();
  if (submit.disabled) return;
  submit.disabled = true;
  error.textContent = "";
  try {
    const response = await fetch("/console/login", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-HoneyHit-Console": "1" },
      body: JSON.stringify({ username: form.elements.username.value, password: form.elements.password.value }),
      redirect: "error"
    });
    if (response.ok) {
      location.replace("/console/");
      return;
    }
    const result = await response.json();
    error.textContent = result.error?.message || "登录失败，请重试。";
  } catch {
    error.textContent = "无法连接后台，请检查网络后重试。";
  } finally {
    form.elements.password.value = "";
    submit.disabled = false;
  }
};
