(() => {
  const key = "feiyu-studio-theme";
  const validTheme = (value) => value === "light" || value === "dark" ? value : null;
  let preference = null;
  try {
    preference = validTheme(window.localStorage.getItem(key));
  } catch {
    // The switch remains usable in this session if storage is unavailable.
  }

  function renderTheme() {
    const theme = preference ?? "dark";
    const root = document.documentElement;
    if (root.dataset.theme !== theme) {
      root.dataset.theme = theme;
      document.dispatchEvent(new Event("studio-theme-change"));
    }
    document.querySelector('meta[name="theme-color"]')?.setAttribute("content", theme === "dark" ? "#0d1018" : "#f5f7fc");
    for (const button of document.querySelectorAll("[data-theme-choice]")) {
      button.setAttribute("aria-pressed", String(button.dataset.themeChoice === theme));
    }
  }

  // Apply the saved appearance or Moonlit Studio before the first paint.
  renderTheme();
  window.addEventListener("storage", (event) => {
    if (event.key === key || event.key === null) {
      preference = validTheme(event.newValue);
      renderTheme();
    }
  });
  function bindThemeButtons() {
    for (const button of document.querySelectorAll("[data-theme-choice]")) {
      button.addEventListener("click", () => {
        preference = validTheme(button.dataset.themeChoice);
        try {
          window.localStorage.setItem(key, preference);
        } catch {
          // Applying the choice does not depend on writing the preference.
        }
        renderTheme();
      });
    }
    renderTheme();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", bindThemeButtons, {once: true});
  } else {
    bindThemeButtons();
  }
})();
