// The build includes kind, title, css and mount() inside this AMD module.
function Widget() {
  const self = this;
  let dispose = null,
    wait = null,
    timeout = 0,
    notice = null;
  function code() {
    let settings = {};
    try {
      settings = self.get_settings?.() || {};
    } catch {}
    return settings.widget_code || self.params?.widget_code || self.params?.code || '';
  }
  function clearWait() {
    if (wait) wait.disconnect();
    wait = null;
    window.clearTimeout(timeout);
  }
  function unmount() {
    clearWait();
    if (dispose) dispose();
    dispose = null;
  }
  function settings(body) {
    const root = body?.nodeType ? body : body?.[0];
    const prefix = code();
    const custom =
      (prefix && document.getElementById(prefix + '_custom_content')) ||
      root?.querySelector('[id$="_custom_content"]');
    const field =
      (prefix && document.getElementById(prefix + '_custom')) ||
      root?.querySelector('input[id$="_custom"]');
    if (custom || root) {
      notice?.remove();
      notice = document.createElement('p');
      notice.className = 'rkrs-workforce-info-' + kind;
      notice.style.cssText =
        'padding:12px 14px;margin:12px 0;line-height:1.5;color:#29445c;background:#eff6ff;border-radius:8px;font-size:14px';
      notice.textContent =
        'После установки откройте «Настройки» → «' +
        title +
        '» в amoCRM. Внутри доступны «Рабочая область» и «Настройки». Для подключения к Core пройдите авторизацию amoCRM для этой интеграции.';
      if (kind === 'distribution') {
        const mark = document.createElement('span');
        mark.setAttribute('aria-hidden', 'true');
        mark.style.cssText =
          'display:inline-flex;float:left;margin:2px 12px 6px 0;padding:7px;color:white;background:#3559c7;border-radius:10px';
        mark.innerHTML =
          '<svg width="24" height="24" viewBox="0 0 48 48" fill="none" stroke="currentColor" stroke-width="4" stroke-linecap="round" stroke-linejoin="round"><rect x="16" y="4.5" width="16" height="11" rx="3"/><path d="M24 16v8m-13 15V28a4 4 0 0 1 4-4h18a4 4 0 0 1 4 4v11M4 34l7 7 7-7m12 0 7 7 7-7"/></svg>';
        notice.prepend(mark);
      }
      (custom || root).append(notice);
    }
    if (field && !field.value) {
      field.value = JSON.stringify({ version: 2 });
      field.dispatchEvent(new Event('change', { bubbles: true }));
    }
    return true;
  }
  function tryMount() {
    const prefix = code();
    const target =
      (prefix && document.getElementById('work-area-' + prefix)) ||
      document.getElementById('list_page_holder');
    if (!target) return false;
    clearWait();
    const host = document.createElement('div');
    host.className = 'rkrs-workforce-private-' + kind;
    host.setAttribute('lang', 'ru');
    host.style.cssText =
      'display:block;min-width:0;max-width:100%;width:100%;flex:1 1 auto;box-sizing:border-box';
    // Keep the rest of the amoCRM settings page intact when the holder is shared.
    for (const child of Array.from(target.children)) {
      if (child.classList.contains('rkrs-workforce-private-' + kind)) child.remove();
    }
    target.append(host);
    function fit() {
      const bounds = host.getBoundingClientRect();
      let bottom = window.innerHeight - 4;
      for (let p = host.parentElement; p && p !== document.body; p = p.parentElement) {
        const rect = p.getBoundingClientRect();
        if (rect.height > 300 && getComputedStyle(p).overflowY !== 'visible')
          bottom = Math.min(bottom, rect.bottom);
      }
      const next = Math.max(320, Math.floor(bottom - Math.max(0, bounds.top))) + 'px';
      if (host.style.getPropertyValue('--wf-height') !== next)
        host.style.setProperty('--wf-height', next);
    }
    fit();
    const lifetime = new AbortController();
    const core = createCore(self, lifetime.signal, (request) =>
      activateInstallation(host, request, lifetime.signal),
    );
    let stop;
    async function load() {
      host.textContent = 'Загружаем «' + title + '»…';
      try {
        const initial = await core.bootstrap();
        if (lifetime.signal.aborted || !host.isConnected) return;
        host.replaceChildren();
        stop = mount(host, kind, title, core, initial, css);
      } catch (error) {
        if (lifetime.signal.aborted) return;
        const panel = host.shadowRoot || host;
        const message = document.createElement('p');
        message.setAttribute('role', 'alert');
        message.textContent = coreMessage(error);
        const retry = document.createElement('button');
        retry.textContent = 'Повторить';
        retry.onclick = advancedSettings;
        panel.replaceChildren(message, retry);
      }
    }
    load();
    const observer = new MutationObserver(() => {
      if (!host.isConnected) {
        remove();
        if (dispose === remove) dispose = null;
      }
    });
    const resize = new ResizeObserver(fit);
    const firstFrame = requestAnimationFrame(fit);
    function remove() {
      observer.disconnect();
      resize.disconnect();
      cancelAnimationFrame(firstFrame);
      window.removeEventListener('resize', fit);
      lifetime.abort();
      stop?.();
      host.remove();
    }
    resize.observe(target);
    observer.observe(document.body, { childList: true, subtree: true });
    window.addEventListener('resize', fit);
    dispose = remove;
    return true;
  }
  function advancedSettings() {
    unmount();
    if (!tryMount()) {
      wait = new MutationObserver(tryMount);
      wait.observe(document.body, { childList: true, subtree: true });
      timeout = window.setTimeout(clearWait, 4000);
    }
    return true;
  }
  function onClose() {
    notice?.remove();
    notice = null;
    return true;
  }
  const ok = () => true;
  self.callbacks = {
    render: ok,
    init: ok,
    bind_actions: ok,
    settings,
    advancedSettings,
    onSave: ok,
    onInstall: ok,
    onClose,
    destroy() {
      onClose();
      unmount();
      return true;
    },
  };
  return self;
}
return Widget;
