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
    document.querySelector('meta[name="theme-color"]')?.setAttribute("content", theme === "dark" ? "#1E1E22" : "#F5F5F7");
    for (const button of document.querySelectorAll("[data-theme-choice]")) {
      button.setAttribute("aria-pressed", String(button.dataset.themeChoice === theme));
    }
  }

  // Apply the saved appearance, or the dark default when no preference exists,
  // before the first paint. The static html[data-theme="light"] attribute is the
  // no-script fallback; the console's own default is dark.
  renderTheme();
  window.addEventListener("storage", (event) => {
    if (event.key === key || event.key === null) {
      preference = validTheme(event.newValue);
      renderTheme();
    }
  });
  document.addEventListener("DOMContentLoaded", () => {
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
  }, {once: true});
})();
