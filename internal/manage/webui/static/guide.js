/*
 * Pure onboarding progress computation shared by the admin console UI and the
 * automated tests. No DOM or network access in this file.
 *
 * Usage in the page: window.TokiLifeGuide.computeGuideProgress(state)
 * Usage in Node:      require("./guide.js").computeGuideProgress(state)
 */
(function (root, factory) {
  "use strict";
  const api = factory();
  if (typeof module === "object" && module && module.exports) {
    module.exports = api;
  }
  if (root) {
    root.TokiLifeGuide = api;
  }
})(typeof globalThis !== "undefined" ? globalThis : this, function () {
  "use strict";

  function toCount(value) {
    const n = Number(value);
    return Number.isFinite(n) && n > 0 ? Math.floor(n) : 0;
  }

  /**
   * Computes the four onboarding steps from interface data:
   *   albums                - built albums (characters with album_id)
   *   totalShareable        - daily photos in albums
   *   authorizedAlbumCount  - albums with chat access enabled
   *   boundSessionCount     - bound chat sessions
   *   apiKeyConfigured      - ARK API key saved (optional step)
   */
  function computeGuideProgress(input) {
    const data = input || {};
    const albumCount = Array.isArray(data.albums) ? data.albums.length : toCount(data.albumCount);
    const totalShareable = toCount(data.totalShareable);
    const authorizedAlbumCount = toCount(data.authorizedAlbumCount);
    const boundSessionCount = toCount(data.boundSessionCount);
    const apiKeyConfigured = Boolean(data.apiKeyConfigured);
    const apiKeyMasked = typeof data.apiKeyMasked === "string" ? data.apiKeyMasked : "";

    const step3Done = authorizedAlbumCount > 0 && boundSessionCount > 0;
    let step3Status = "尚未开启聊天权限，也没有绑定会话";
    if (authorizedAlbumCount > 0 && boundSessionCount === 0) {
      step3Status = `已开启 ${authorizedAlbumCount} 个相册的聊天权限，请继续绑定最近会话`;
    } else if (authorizedAlbumCount === 0 && boundSessionCount > 0) {
      step3Status = `已有 ${boundSessionCount} 个会话绑定，请确认目标相册已开启聊天权限`;
    } else if (step3Done) {
      step3Status = `已开启 ${authorizedAlbumCount} 个相册的聊天权限 · 已绑定 ${boundSessionCount} 个会话`;
    }

    const steps = [
      {
        key: "album",
        step: 1,
        title: "建立角色相册",
        optional: false,
        done: albumCount > 0,
        desc: "为喜欢的角色建册，不影响原有聊天和记忆。",
        status: albumCount > 0 ? `已建立 ${albumCount} 个角色相册` : "还没有角色相册",
        primaryLabel: albumCount > 0 ? "查看角色管理" : "新建角色相册",
        action: "step1",
      },
      {
        key: "shareable",
        step: 2,
        title: "准备日常照片",
        optional: false,
        done: totalShareable > 0,
        desc: "导入本地照片无需 API Key，也可以去生图工坊创作后一键存入。",
        status:
          totalShareable > 0
            ? `已有 ${totalShareable} 张日常照片`
            : "还没有日常照片（导入本地照片无需 API Key）",
        primaryLabel: totalShareable > 0 ? "继续导入" : "导入照片",
        secondaryLabel: totalShareable > 0 ? "" : "去工坊创作",
        action: "step2",
      },
      {
        key: "access",
        step: 3,
        title: "配置聊天接入",
        optional: false,
        done: step3Done,
        desc: "选择 4 档聊天权限，再从最近会话一键绑定。",
        status: step3Status,
        primaryLabel: "去配置聊天接入",
        action: "step3",
      },
      {
        key: "apiKey",
        step: 4,
        title: "按需配置生图与补图",
        optional: true,
        done: apiKeyConfigured,
        desc: "只用已有照片可直接跳过；需要工坊生图或自动补图时，再到「系统设置 → 生图服务」填火山方舟 API Key。",
        status: apiKeyConfigured
          ? `API Key 已配置${apiKeyMasked ? `（${apiKeyMasked}）` : ""}，可使用工坊与自动补图`
          : "未配置 API Key（可选；只用已有照片可跳过）",
        primaryLabel: "去系统设置",
        action: "step4",
      },
    ];

    const totalCount = steps.length;
    const doneCount = steps.filter((item) => item.done).length;
    const allDone = doneCount === totalCount;
    const percent = Math.round((doneCount / totalCount) * 100);

    return {
      steps,
      doneCount,
      totalCount,
      allDone,
      percent,
      progressText: allDone ? `已就绪 ${doneCount}/${totalCount}` : `${doneCount}/${totalCount}`,
    };
  }

  return {
    computeGuideProgress: computeGuideProgress,
  };
});