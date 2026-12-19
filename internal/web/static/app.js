// Мгновенно показывает сообщение пользователя и индикатор, пока агент думает.
// Ответ агента htmx добавляет в конец #messages.
function startTurn(form) {
  const input = form.querySelector("textarea");
  const box = document.getElementById("messages");
  const user = document.createElement("div");
  user.className = "msg user";
  user.textContent = input.value.trim();
  box.appendChild(user);

  const pending = document.createElement("div");
  pending.className = "msg bot pending";
  pending.id = "pending";
  pending.innerHTML = '<span class="dots"><i></i><i></i><i></i></span> Ищу ответ…';
  box.appendChild(pending);

  // Параметры запроса htmx собрал до этого события, поле можно очистить.
  input.value = "";
  scrollDown();
}

function endTurn(form, event) {
  document.getElementById("pending")?.remove();
  if (!event.detail.successful) {
    const err = document.createElement("div");
    err.className = "msg bot error";
    err.textContent = event.detail.xhr?.responseText?.trim() || "Сервер не ответил. Попробуйте еще раз.";
    document.getElementById("messages").appendChild(err);
  }
  scrollDown();
  form.querySelector("textarea").focus();
}

function scrollDown() {
  window.scrollTo({ top: document.body.scrollHeight, behavior: "smooth" });
}

document.addEventListener("DOMContentLoaded", () => {
  const form = document.getElementById("chat-form");
  if (!form) return;
  const input = form.querySelector("textarea");

  // Enter — отправить, Shift+Enter — новая строка.
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      if (input.value.trim() !== "") form.requestSubmit();
    }
  });

  document.querySelectorAll("button.example").forEach((btn) => {
    btn.addEventListener("click", () => {
      if (input.disabled) return;
      input.value = btn.textContent;
      form.requestSubmit();
    });
  });

  window.scrollTo(0, document.body.scrollHeight);
});
