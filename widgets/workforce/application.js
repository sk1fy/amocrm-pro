function mount(host, kind, title, core, initial, css) {
  const dist = kind === 'distribution';
  const ui = host.attachShadow({ mode: 'open' });
  const lifetime = new AbortController();
  const { signal } = lifetime;
  const style = document.createElement('style');
  style.textContent = css;
  const viewport = document.createElement('div');
  viewport.className = 'viewport';
  viewport.innerHTML =
    '<div id="root"></div><dialog id="modal"></dialog><div id="toast" role="status"></div>';
  ui.append(style, viewport);
  let counter = 0;
  const actions = new Map();
  function register(handler) {
    actions.set(++counter, handler);
    return counter;
  }
  // Only bind handlers created while building this fragment. Detached nodes can be collected.
  function fill(node, html) {
    node.innerHTML = html;
    // Keep native keyboard interaction and form serialization.
    for (const select of node.querySelectorAll('select')) {
      const box = document.createElement('span');
      box.className = 'select-box';
      select.replaceWith(box);
      box.append(select);
    }
    for (const button of node.querySelectorAll('[data-action]')) {
      const id = Number(button.dataset.action);
      const handler = actions.get(id);
      if (handler) button.addEventListener('click', handler);
      actions.delete(id);
      button.removeAttribute('data-action');
    }
  }

  const icons = {
    calendar:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="5" width="18" height="16" rx="3"/><path d="M7 3v4m10-4v4M3 10h18M8.5 15l2.5 2.5 4.5-4.5"/></svg>',
    flow: '<svg viewBox="0 0 48 48" fill="none" stroke="currentColor" stroke-width="4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="16" y="4.5" width="16" height="11" rx="3"/><path d="M24 16v8m-13 15V28a4 4 0 0 1 4-4h18a4 4 0 0 1 4 4v11M4 34l7 7 7-7m12 0 7 7 7-7"/></svg>',
    users:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/></svg>',
    clock:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/></svg>',
    check:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="m9 12 2 2 4-4"/></svg>',
    plus: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5 12h14"/><path d="M12 5v14"/></svg>',
    left: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m15 18-6-6 6-6"/></svg>',
    right:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m9 18 6-6-6-6"/></svg>',
    up: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m18 15-6-6-6 6"/></svg>',
    down: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>',
    settings:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 7h-9"/><path d="M14 17H5"/><circle cx="17" cy="17" r="3"/><circle cx="7" cy="7" r="3"/></svg>',
    edit: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z"/><path d="m15 5 4 4"/></svg>',
    reset:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/></svg>',
    x: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M18 6 6 18"/><path d="m6 6 12 12"/></svg>',
    queue:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 12h11"/><path d="M10 18h11"/><path d="M10 6h11"/><path d="M4 10h2"/><path d="M4 6h1v4"/><path d="M6 18H4c0-1 2-2 2-3s-1-1.5-2-1"/></svg>',
    info: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="M12 16v-4"/><path d="M12 8h.01"/></svg>',
    eye: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0"/><circle cx="12" cy="12" r="3"/></svg>',
    search:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/></svg>',
    compact:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="15 3 21 3 21 9"/><polyline points="9 21 3 21 3 15"/><line x1="21" x2="14" y1="3" y2="10"/><line x1="3" x2="10" y1="21" y2="14"/></svg>',
    send: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14.536 21.686a.5.5 0 0 0 .937-.024l6.5-19a.496.496 0 0 0-.635-.635l-19 6.5a.5.5 0 0 0-.024.937l7.93 3.18a2 2 0 0 1 1.112 1.11z"/><path d="m21.854 2.147-10.94 10.939"/></svg>',
    pause:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="14" y="4" width="4" height="16" rx="1"/><rect x="6" y="4" width="4" height="16" rx="1"/></svg>',
    play: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polygon points="6 3 20 12 6 21 6 3"/></svg>',
    userplus:
      '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><line x1="19" x2="19" y1="8" y2="14"/><line x1="22" x2="16" y1="11" y2="11"/></svg>',
  };
  const I = (name) => icons[name] || '';
  const $ = (id) => ui.getElementById(id),
    esc = (x) =>
      String(x)
        .replaceAll('&', '&amp;')
        .replaceAll('<', '&lt;')
        .replaceAll('>', '&gt;')
        .replaceAll('"', '&quot;')
        .replaceAll("'", '&#39;');
  function B(t, a, i = '', c = '', title = '') {
    return (
      '<button type="button" class="' +
      c +
      '" data-action="' +
      register(a) +
      '" ' +
      (title ? 'aria-label="' + esc(title) + '" title="' + esc(title) + '"' : '') +
      '>' +
      I(i) +
      t +
      '</button>'
    );
  }
  const opts = (o, v) =>
    Object.entries(o)
      .map(
        ([k, t]) =>
          '<option value="' + esc(k) + '" ' + (k == v ? 'selected' : '') + '>' + esc(t) + '</option>',
      )
      .join('');
  const field = (t, h) => '<label class="field">' + t + h + '</label>',
    inp = (n, v, type = 'text', attrs = '') =>
      '<input name="' + n + '" type="' + type + '" value="' + esc(v) + '" required ' + attrs + '>',
    sel = (n, o, v) => '<select name="' + n + '">' + opts(o, v) + '</select>',
    num = (n, v, min = 0) => inp(n, v, 'number', 'min="' + min + '" max="999"');
  const sw = (v, a, label) =>
    '<button type="button" role="switch" aria-checked="' +
    !!v +
    '" aria-label="' +
    esc(label) +
    '" class="toggle ' +
    (v ? 'on' : '') +
    '" data-action="' +
    register(a) +
    '"></button>';
  const badge = (t, c) => '<span class="badge ' + c + '"><i class="dot"></i>' + esc(t) + '</span>',
    tip = (t) => '<div class="tip">' + I('info') + t + '</div>';
  const iso = (d) => d.toISOString().slice(0, 10),
    add = (d, k) => iso(new Date(Date.parse(d) + 86400000 * k)),
    dow = (d) => (new Date(d).getUTCDay() + 6) % 7,
    week = (d) => add(d, -dow(d)),
    fmt = (d, extra = {}) =>
      new Date(d).toLocaleDateString('ru-RU', {
        timeZone: 'UTC',
        day: 'numeric',
        month: 'long',
        ...extra,
      }),
    short = (d) => fmt(d, { month: 'short' }),
    days = ['Пн', 'Вт', 'Ср', 'Чт', 'Пт', 'Сб', 'Вс'];
  const colors = [
    '#daebff:#25559b',
    '#ede3ff:#6c48aa',
    '#ffead9:#ae5525',
    '#d4f4ef:#127e73',
    '#fce1ec:#a13b69',
    '#e4eafb:#455f9b',
    '#ffefbc:#95650c',
    '#dbeee2:#23764b',
    '#fbe1ff:#8454a3',
    '#ddebf4:#306080',
  ];
  const types = {
      work: 'Смена',
      off: 'Выходной',
      vac: 'Отпуск',
      sick: 'Больничный',
      trip: 'Командировка',
    },
    periods = { day: 'День', week: 'Неделя', month: 'Месяц' };
  const groupDefaults = () => ({ enabled: true, max: 2, stage: 0, limit: 8, period: 'day' });
  let currentId = 1,
    editGroup = null,
    groupSearch = '',
    groupFilter = 'all',
    findMember = '';
  function cur() {
    return s.groups.find((o) => o.id === currentId) || s.groups[0];
  }
  function member(id) {
    return { ...s.people[id], ...cur().members[id] };
  }
  function withGroup(o, fn) {
    let last = currentId;
    currentId = o.id;
    try {
      return fn();
    } finally {
      currentId = last;
    }
  }
  let inGroup = false;
  function openGroup(id, i = 0) {
    currentId = id;
    inGroup = true;
    tab = i;
    selectedFilter = 'all';
    historyFilter = 'all';
    plan = add(s.date, 1);
    render();
    viewport.scrollTop = 0;
  }
  function homeGroups() {
    inGroup = false;
    tab = 0;
    render();
    viewport.scrollTop = 0;
  }
  function isList() {
    return dist && !inGroup;
  }
  function groupNav() {
    return (
      '<div class="row wrap gnav">' +
      B(
        'Все группы',
        () => {
          homeGroups();
        },
        'left',
        'plain link',
      ) +
      '<span class="divider"></span><select aria-label="Группа распределения" data-change="group">' +
      opts(Object.fromEntries(s.groups.map((o) => [o.id, o.groupName])), cur().id) +
      '</select><small>' +
      esc(cur().pipeline) +
      ' → ' +
      esc(cur().stageName) +
      '</small></div>'
    );
  }
  function groupCards() {
    const query = groupSearch.trim().toLowerCase();
    const list = s.groups.filter(
      (o) =>
        (groupFilter === 'all' || o.active === (groupFilter === 'yes')) &&
        [o.groupName, o.pipeline, o.stageName, ...o.group.map((i) => s.people[i].name)]
          .join(' ')
          .toLowerCase()
          .includes(query),
    );
    if (!list.length) return '<div class="empty">Группы не найдены</div>';

    const avatar = (p) => {
      const [bg, text] = colors[p.id % colors.length].split(':');
      const initials = p.name
        .trim()
        .split(/\s+/)
        .slice(0, 2)
        .map((part) => part[0])
        .join('');
      return `<span class="avatar" style="background:${bg};color:${text}">${esc(initials)}</span>`;
    };
    const stat = (label, value) => `<div><dt>${label}</dt><dd>${value}</dd></div>`;
    return list
      .map((o) =>
        withGroup(o, () => {
          const members = group();
          const available = members.filter((p) => !reason(p)).length;
          const assigned = assignedToday(o);
          const shown = members.slice(0, 3);
          const extra = members.length - shown.length;
          const remainder = extra ? `<span class="avatar gc-overflow">+${extra}</span>` : '';
          const hours = o.hours ? `${esc(o.a)}–${esc(o.b)} ${esc(s.timezone)}` : 'Круглосуточно';
          const missing = o.linked && !s.installed;
          const shifts = missing ? 'Нет доступа к сменам' : o.linked ? 'По сменам' : 'Без учёта смен';
          const settings = B(
            '',
            () => openGroup(o.id, 4),
            'settings',
            'gc-settings',
            'Настройки группы ' + o.groupName,
          );
          const open = B(
            'Открыть',
            () => openGroup(o.id),
            'right',
            'open',
            'Открыть группу ' + o.groupName,
          );
          return `<article class="panel gcard">
            <div class="gc-heading">
              <h2>${esc(o.groupName)}</h2>
              ${badge(o.active ? 'Включено' : 'На паузе', o.active ? 'green' : 'gray')}
            </div>
            <div class="gc-route">${o.pipelineId ? '<span class="route-source">amoCRM</span>' : ''}<span>${esc(o.pipeline)}</span>${I('right')}<span>${esc(o.stageName)}</span></div>
            <dl class="gc-metrics">
              ${stat('Доступны', available + ' <span>/ ' + members.length + '</span>')}
              ${stat('Ожидают', o.waiting)}
              ${stat('Выдано сегодня', assigned)}
            </dl>
            <div class="gc-hours">
              <span>${I('clock')}${hours}</span>
              <span class="${missing ? 'danger' : ''}">${I('calendar')}${shifts}</span>
            </div>
            <div class="gc-footer">
              <div class="gc-team">
                <span class="gc-avatars" aria-hidden="true">${shown.map(avatar).join('')}${remainder}</span>
                <span>${members.length} в группе</span>
              </div>
              <div class="gc-buttons">${settings}${open}</div>
            </div>
          </article>`;
        }),
      )
      .join('');
  }
  function groupsHome() {
    let activeCount = s.groups.filter((o) => o.active).length;
    return `<section class="groupsHome"><div class="between wrap gh"><div><h2>Группы распределения · ${s.groups.length}</h2><small>Включено ${activeCount} из ${s.groups.length} · У каждой группы своя очередь, лимиты и план</small></div><div class="row wrap"><label class="search">${I('search')}<input type="search" placeholder="Группа, этап или сотрудник" value="${esc(groupSearch)}" data-input="groups"></label><select aria-label="Статус группы" data-change="groups">${opts({ all: 'Все статусы', yes: 'Включены', no: 'На паузе' }, groupFilter)}</select></div></div><div class="cards" id="cards">${groupCards()}</div></section>`;
  }
  function sameRoute(a, b) {
    return a.pipelineId === b.pipelineId && a.stageId === b.stageId;
  }
  function conflict(o) {
    return s.groups.find((x) => x.id !== o.id && o.active && x.active && sameRoute(o, x));
  }

  let groupCatalog, groupRequest;
  function clearGroupCatalog() {
    groupRequest?.abort();
    groupRequest = null;
    groupCatalog = null;
  }
  signal.addEventListener('abort', clearGroupCatalog, { once: true });
  $('modal').addEventListener('close', () => {
    if (!$('modal').open && $('modal').classList.contains('groupEditor')) {
      clearGroupCatalog();
      editGroup = null;
      $('modal').replaceChildren();
    }
  });

  function crmProfile(user, existing) {
    return {
      calendar: false,
      template: 0,
      exceptions: {},
      position: '',
      phone: '',
      fired: false,
      ...existing,
      id: user.id,
      amoUserId: user.id,
      name: user.name,
      role: user.role,
    };
  }
  function buildCatalog(routes, users) {
    const byUserId = new Map();
    for (const user of users) {
      const profile = crmProfile(user, s.people[user.id]);
      byUserId.set(user.id, { profile, groupId: user.groupId });
    }
    return { routes, byUserId };
  }
  function crmOptions(items, selected, placeholder) {
    const counts = new Map();
    for (const entry of items) counts.set(entry.name, (counts.get(entry.name) || 0) + 1);
    const option = (value, caption) =>
      '<option value="' +
      esc(value) +
      '" ' +
      (String(value) === String(selected) ? 'selected' : '') +
      '>' +
      esc(caption) +
      '</option>';
    return (
      option('', placeholder) +
      items
        .map((item) =>
          option(item.id, item.name + (counts.get(item.name) > 1 ? ' · ID ' + item.id : '')),
        )
        .join('')
    );
  }
  function groupField(name) {
    return $('modal').querySelector('[name="' + name + '"]');
  }
  function readRoute() {
    const routeId = groupField('pipeline').value;
    const statusId = groupField('stageName').value;
    const route = groupCatalog?.routes.find((p) => p.id === Number(routeId));
    const stage = route?.stages.find((t) => t.id === Number(statusId));
    return stage
      ? { pipelineId: route.id, stageId: stage.id, pipeline: route.name, stageName: stage.name }
      : null;
  }
  function refreshStages(initial = false) {
    const pipeline = groupField('pipeline').value;
    const field = groupField('stageName');
    const route = groupCatalog.routes.find((p) => p.id === Number(pipeline));
    const stages = route?.stages || [];
    const existing = initial && stages.some((row) => row.id === editGroup.stageId);
    const selected = existing ? editGroup.stageId : '';
    const prompt = !pipeline
      ? 'Сначала выберите воронку'
      : route && !stages.length
        ? 'Нет доступных этапов'
        : 'Выберите этап';
    field.innerHTML = crmOptions(stages, selected, prompt);
    field.disabled = !stages.length;
    routeFeedback(initial);
  }
  function routeFeedback(initial = false) {
    const route = readRoute();
    const target = $('routeNote');
    const used = route && conflict({ ...route, id: editGroup.id, active: groupField('active').checked });
    target.classList.toggle('warn', !!used);
    target.textContent = used
      ? 'Этап уже использует группа «' +
        used.groupName +
        '». Выберите другой этап или сохраните группу на паузе.'
      : initial && editGroup.pipelineId && !route
        ? 'Сохранённая воронка или этап больше недоступны. Выберите новый этап.'
        : '';
    $('deskmsg').textContent = '';
  }
  function showGroupCatalog() {
    const { routes } = groupCatalog;
    const pipeline = groupField('pipeline');
    const selected = routes.some((row) => row.id === editGroup.pipelineId) ? editGroup.pipelineId : '';
    pipeline.innerHTML = crmOptions(routes, selected, 'Выберите воронку');
    pipeline.disabled = false;
    refreshStages(true);
    $('modal').querySelector('[data-input="member"]').disabled = false;
    $('modal').querySelector('.deskfoot .primary').disabled = false;
    $('catalogStatus').hidden = true;
    fillManagers();
    fillMembers();
  }

  async function fetchGroupCatalog() {
    clearGroupCatalog();
    const request = new AbortController();
    groupRequest = request;
    const note = $('catalogStatus');
    const current = () => groupRequest === request && note.isConnected && $('modal').open;
    note.hidden = false;
    note.textContent = 'Загружаем сотрудников, воронки и этапы amoCRM…';
    const timer = setTimeout(() => request.abort(), 20000);
    let routes, users;
    try {
      ({ pipelines: routes = [], users = [] } = await core.references(request.signal));
      if (!current()) return;
      if (!routes.length) throw Error('empty-routes');
      if (!users.length) throw Error('empty-users');
    } catch (error) {
      if (!current()) return;
      request.abort();
      const message =
        error.status === 403
          ? 'Недостаточно прав. Для загрузки сотрудников откройте виджет под администратором amoCRM.'
          : error.status === 401
            ? 'Обновите страницу и войдите в amoCRM снова.'
            : error.status === 429
              ? 'Лимит запросов amoCRM исчерпан. Попробуйте через минуту.'
              : error.message === 'empty-routes'
                ? 'В аккаунте нет доступных воронок. Проверьте настройки amoCRM.'
                : error.message === 'empty-users'
                  ? 'В аккаунте нет активных сотрудников.'
                  : 'Не удалось загрузить данные amoCRM. Проверьте подключение и повторите попытку.';
      fill(
        note,
        '<span role="alert">' + message + '</span>' + B('Повторить', fetchGroupCatalog, 'reset', 'mini'),
      );
      return;
    } finally {
      clearTimeout(timer);
      if (groupRequest === request) groupRequest = null;
    }
    groupCatalog = buildCatalog(routes, users);
    showGroupCatalog();
  }
  function unavailableMember(id) {
    return s.people[id]?.amoUserId && groupCatalog && !groupCatalog.byUserId.has(id);
  }
  function memberCaption(id, profile) {
    if (unavailableMember(id)) return 'Недоступен в amoCRM · отключите или уберите из группы';
    const source = 'ID ' + profile.amoUserId;
    return source + (editGroup.linked && s.installed ? ' · ' + status(profile) : '');
  }
  function commitGroupPeople(o) {
    for (const id of o.group) {
      const profile = groupCatalog.byUserId.get(id)?.profile;
      if (profile) s.people[id] = profile;
    }
  }
  function toggleGroup() {
    let o = cur(),
      x = conflict({ ...o, active: !o.active });
    if (x)
      return toast(
        'Этот этап уже использует группа «' +
          x.groupName +
          '». Выберите другой этап или приостановите ту группу.',
      );
    if (!o.active && !confirmActivation()) return;
    o.active = !o.active;
    update(o.active ? 'Распределение включено' : 'Группа на паузе');
  }
  function groupLink(id) {
    let o = s.groups.find((x) => x.id === id);
    if (!o.linked && !s.installed)
      return toast('Откройте «График работы» и разрешите доступ к сменам в настройках');
    o.linked = !o.linked;
    update('Учёт смен изменён · ' + o.groupName);
  }
  function confirmActivation() {
    return (
      snapshot.mode !== 'active' ||
      window.confirm(
        'Настройки аккаунта разрешают реальные назначения. Включить обработку сделок для этой группы?',
      )
    );
  }
  function startGroup(create = false) {
    if (!snapshot.is_admin) return;
    findMember = '';
    editGroup = create
      ? {
          group: [],
          managerIds: [],
          groupName: '',
          active: false,
          keepCurrent: false,
          linked: s.installed && s.preferences.linked,
          hours: false,
          a: '09:00',
          b: '18:00',
          days: [0, 1, 2, 3, 4],
          order: s.preferences.order,
          pipeline: '',
          stageName: '',
          members: {},
          plans: {},
          history: [],
          queue: [],
          cursor: 0,
          stats: {},
          waiting: 0,
        }
      : structuredClone(cur());
    let o = editGroup;
    let checkbox = (k, t, d) =>
      '<label class="growcheck"><input type="checkbox" name="' +
      k +
      '" ' +
      (o[k] ? 'checked' : '') +
      (k === 'linked' && !s.installed && !o.linked ? ' disabled' : '') +
      (k === 'active' ? ' data-change="groupActive"' : '') +
      (k === 'hours' ? ' data-change="hours"' : k === 'linked' ? ' data-change="shifts"' : '') +
      '><span><b>' +
      t +
      '</b><small>' +
      d +
      '</small></span></label>';
    openDesk(
      'groupEditor',
      `<div class="deskhead"><div><h2>${create ? 'Новая группа распределения' : 'Настройки группы'}</h2><small>Новые группы по умолчанию на паузе</small></div>${B(
        '',
        () => {
          closeModal();
        },
        'x',
        'plain',
        'Закрыть',
      )}</div>
<div class="deskbody"><section>${field('Название группы', inp('groupName', o.groupName, 'text', 'maxlength="50" placeholder="Например, Первичные продажи"'))}
<div id="catalogStatus" class="catalog-status" role="status"></div>
<div class="grid route-grid"><label class="field">Воронка<select name="pipeline" data-change="pipeline" disabled><option value="">Выберите воронку</option></select></label>
<label class="field">Этап<select name="stageName" data-change="stageName" disabled><option value="">Сначала выберите воронку</option></select></label></div>
<small id="routeNote" aria-live="polite"></small>
${field('Выдача сделок из очереди', sel('order', { old: 'Сначала старые', new: 'Сначала новые' }, o.order))}
${checkbox('active', 'Распределение включено', 'Включите, когда правило готово к обработке сделок.') + checkbox('keepCurrent', 'Сохранять текущего ответственного', 'Если сотрудник доступен, сделка останется у него и не займёт лимит выдачи.')}</section>
<section><div class="between"><h3>Сотрудники и порядок очереди</h3><small id="mcount"></small></div><small>Выберите активных пользователей amoCRM. Лимиты действуют внутри этой группы.</small>
<div id="editMembers"></div><label class="search">${I('search')}<input type="search" placeholder="Поиск в amoCRM по имени или ID" data-input="member" disabled></label><div id="choices"></div></section>
<section><h3>Кураторы группы</h3><small>Куратор может управлять очередью, составом и лимитами, если все участники из его отдела.</small><div id="managers"></div></section>
<section><h3>Расписание</h3>${checkbox('linked', 'Учитывать график сотрудников', s.installed ? 'Пропускать сотрудников вне смены и без графика.' : 'Откройте «График работы» и разрешите доступ к сменам.') + checkbox('hours', 'Ограничить часы выдачи', 'Часовой пояс ' + esc(s.timezone) + '. При включённом графике действуют оба условия.')}<div id="ghours" ${o.hours ? '' : 'hidden'}>${dayPicker(o) + times(o.a, o.b)}</div></section></div>
<div class="deskfoot"><small role="alert" id="deskmsg"></small><div class="row">${
        B('Отмена', () => {
          closeModal();
        }) +
        B(
          create ? 'Создать группу' : 'Сохранить',
          () => {
            storeGroup();
          },
          'check',
          'primary',
        )
      }</div></div>`,
    );
    $('modal').querySelector('.deskfoot .primary').disabled = true;
    fetchGroupCatalog();
    if (create) $('modal').querySelector('[name=groupName]').focus();
  }
  function availability(p) {
    return cur().linked && s.installed ? status(p) : 'Без учёта смен';
  }
  function fillChoices() {
    if (!groupCatalog) return;
    const q = findMember.toLocaleLowerCase('ru').trim();
    const picked = new Set(editGroup.group);
    const available = Array.from(groupCatalog.byUserId.values()).filter(
      ({ profile: p }) =>
        !p.fired &&
        !picked.has(p.id) &&
        [p.name, p.amoUserId].join(' ').toLocaleLowerCase('ru').includes(q),
    );
    const rows = available.map(({ profile: p }) => {
      const hint = 'ID ' + p.amoUserId;
      const tag = editGroup.linked && s.installed ? badge(status(p), active(p) ? 'green' : 'gray') : '';
      return B(
        person(p, hint) + tag + I('plus'),
        () => pickMember(p.id),
        '',
        'pickrow',
        'Добавить · ' + p.name + ' · ' + p.amoUserId,
      );
    });
    fill(
      $('choices'),
      rows.join('') ||
        '<small>' + (q ? 'Сотрудники не найдены' : 'Все доступные сотрудники добавлены') + '</small>',
    );
    $('choices').scrollTop = 0;
  }
  function pickMember(id) {
    let o = editGroup;
    if (!groupCatalog?.byUserId.has(id) || o.group.includes(id)) return;
    o.members[id] ??= groupDefaults();
    o.members[id].enabled = true;
    o.group.push(id);
    findMember = '';
    $('modal').querySelector('input[type=search]').value = '';
    fillMembers();
  }
  function shiftRow(i, d) {
    let a = editGroup.group;
    if (!d) a.splice(i, 1);
    else [a[i], a[i + d]] = [a[i + d], a[i]];
    fillMembers();
  }
  function fillManagers() {
    const ids = (editGroup.managerIds ||= []);
    const users = groupCatalog.byUserId;
    const choices = Array.from(users.values())
      .filter(({ profile, groupId }) => groupId && !ids.includes(profile.id))
      .map(({ profile }) => profile);
    const rows = ids
      .map((id) =>
        line(
          esc(users.get(id)?.profile.name || 'Недоступен'),
          'ID ' + id,
          B(
            'Убрать',
            () => {
              editGroup.managerIds = ids.filter((x) => x !== id);
              fillManagers();
            },
            'x',
            'mini',
          ),
        ),
      )
      .join('');
    fill(
      $('managers'),
      rows +
        field(
          'Добавить куратора',
          '<select data-change="manager">' +
            crmOptions(choices, '', 'Выберите сотрудника') +
            '</select>',
        ),
    );
  }
  function fillMembers() {
    if (!groupCatalog) return;
    let o = editGroup;
    $('mcount').textContent = o.group.length + ' в группе';
    fill(
      $('editMembers'),
      o.group
        .map((id, i) => {
          let m = o.members[id],
            p = groupCatalog.byUserId.get(id)?.profile || s.people[id];
          let limit = (k, name) =>
            field(
              name,
              inp(k, m[k], 'number', 'min="1" max="999" data-input="limit" data-member="' + id + '"'),
            );
          return `<div class="mem"><div class="between wrap"><div class="row"><small>${i + 1}</small>${person(p, memberCaption(id, p))}</div><div class="row tight">${
            sw(
              m.enabled,
              () => {
                editGroup.members[id].enabled = !editGroup.members[id].enabled;
                fillMembers();
              },
              p.name,
            ) +
            (i
              ? B(
                  '',
                  () => {
                    shiftRow(i, -1);
                  },
                  'up',
                  'plain',
                  'Поднять ' + p.name,
                )
              : '') +
            (i < o.group.length - 1
              ? B(
                  '',
                  () => {
                    shiftRow(i, 1);
                  },
                  'down',
                  'plain',
                  'Опустить ' + p.name,
                )
              : '') +
            B(
              '',
              () => {
                shiftRow(i, 0);
              },
              'x',
              'plain',
              'Убрать ' + p.name,
            )
          }</div></div><div class="mlimits">${limit('max', 'Макс. на этапе') + limit('limit', 'Макс. за период') + field('Период', '<select data-change="period" data-member="' + id + '">' + opts(periods, m.period) + '</select>')}</div></div>`;
        })
        .join(''),
    );
    fillChoices();
  }
  function storeGroup() {
    let o = editGroup,
      el = (k) => $('modal').querySelector('[name="' + k + '"]');
    if (!groupCatalog) return;
    for (let k of ['groupName', 'order', 'a', 'b']) o[k] = el(k).value.trim();
    for (let k of ['active', 'linked', 'hours', 'keepCurrent']) o[k] = el(k).checked;
    o.days = Array.from($('ghours').querySelectorAll('input:checked'), (e) => +e.value);
    if (!o.groupName) return warn('Укажите название группы');
    if (s.groups.some((x) => x.id !== o.id && x.groupName.toLowerCase() === o.groupName.toLowerCase()))
      return warn('Это название уже занято');
    const route = readRoute();
    if (!route) return warn('Выберите воронку и её этап');
    if (!o.group.length) return warn('Добавьте хотя бы одного сотрудника');
    for (const id of o.managerIds) {
      const dept = groupCatalog.byUserId.get(id)?.groupId;
      if (!dept || !o.group.every((uid) => groupCatalog.byUserId.get(uid)?.groupId === dept))
        return warn('Куратор и участники должны быть из одного отдела amoCRM.');
    }
    if (o.group.some((id) => unavailableMember(id) && o.members[id].enabled))
      return warn('Отключите или уберите сотрудников, недоступных в amoCRM');
    if (
      o.group.some((id) =>
        [o.members[id].max, o.members[id].limit].some((n) => !Number.isInteger(n) || n < 1 || n > 999),
      )
    )
      return warn('Лимиты должны быть целыми от 1 до 999');
    if (o.hours && (!o.days.length || !o.a || !o.b || o.a >= o.b))
      return warn('Выберите дни и часы в пределах суток');
    let c = conflict({ id: o.id, active: o.active, ...route });
    if (c)
      return warn(
        'Этап занят группой «' + c.groupName + '». Измените этап или создайте правило на паузе.',
      );
    const create = !o.id;
    const prev = create ? null : cur();
    const changedRoute = prev && !sameRoute(prev, route);
    if (o.active && (!prev?.active || changedRoute) && !confirmActivation()) return;
    if (changedRoute && prev.waiting) return warn('Сначала разберите очередь прежнего этапа.');
    if (changedRoute) for (const m of Object.values(o.members)) m.stage = 0;
    Object.assign(o, route);
    commitGroupPeople(o);
    if (create) {
      o.id = s.nextGroup++;
      s.groups.push(o);
    } else {
      o.cursor = prev.cursor % o.group.length;
      s.groups[s.groups.indexOf(prev)] = o;
    }
    clearGroupCatalog();
    closeModal();
    editGroup = null;
    if (create) {
      groupSearch = '';
      groupFilter = 'all';
      openGroup(o.id);
    }
    update(create ? 'Группа создана' : 'Настройки группы сохранены');
  }
  function distSettings() {
    let o = cur();
    return (
      '<div class="panel config pad"><div class="between wrap"><h2>Правило · ' +
      esc(o.groupName) +
      '</h2>' +
      (snapshot.is_admin
        ? B(
            'Изменить настройки',
            () => {
              startGroup();
            },
            'edit',
            'primary',
          )
        : '') +
      '</div>' +
      line(
        'Правило',
        esc(o.pipeline) + ' → ' + esc(o.stageName),
        badge(o.active ? 'Включено' : 'На паузе', o.active ? 'green' : 'gray'),
      ) +
      line(
        'Состав и лимиты',
        o.group.length + ' в группе · лимиты на этапе и за период',
        B(
          'Участники',
          () => {
            go(0);
          },
          'users',
        ),
      ) +
      line(
        'Порядок выдачи',
        'По кругу · ' + (o.order === 'old' ? 'сначала старые' : 'сначала новые'),
        '',
      ) +
      line(
        'Расписание',
        o.hours
          ? o.days.map((i) => days[i]).join(', ') +
              ' · ' +
              esc(o.a) +
              '–' +
              esc(o.b) +
              ' ' +
              esc(s.timezone)
          : 'Круглосуточно',
        '',
      ) +
      line(
        'Учитывать график сотрудников',
        !s.installed
          ? o.linked
            ? 'Нет доступа к сменам. Выдача приостановлена.'
            : 'Для подключения откройте настройки «Графика работы».'
          : o.linked
            ? 'Выдача только во время смены'
            : 'Индивидуальные смены не учитываются',
        sw(
          o.linked,
          () => {
            groupLink(o.id);
          },
          'Учитывать график работы',
        ),
      ) +
      '</div>' +
      tip(
        'История, очередь, планы и лимиты относятся только к этой группе. При смене этапа текущая загрузка на нём обнулится.',
      )
    );
  }
  function dayPicker(t) {
    return (
      '<div class="days">' +
      days
        .map(
          (v, i) =>
            '<label><input type="checkbox" name="days" value="' +
            i +
            '" ' +
            (t.days.includes(i) ? 'checked' : '') +
            '>' +
            v +
            '</label>',
        )
        .join('') +
      '</div>'
    );
  }

  let snapshot = initial,
    s = screenState(initial),
    cal = s.date,
    plan = add(s.date, 1),
    view = s.preferences.view,
    tab = 0,
    busy = false,
    needsReload = false,
    warning = '',
    toastTimer;

  function modeName() {
    return (
      { active: 'Реальные назначения', shadow: 'Проверка без записи в CRM' }[snapshot.mode] ||
      'Обработка отключена'
    );
  }

  function applySnapshot(data) {
    snapshot = data;
    s = screenState(data);
    if (dist && !s.groups.some((g) => g.id === currentId)) {
      currentId = s.groups[0]?.id;
      inGroup = false;
      tab = 0;
    }
    if (plan < s.date) plan = s.date;
    if (!dist) {
      drafts = {};
      mode = 'plan';
      if (data.draft) {
        mode = 'edit';
        for (const p of data.draft.people || []) {
          for (const [date, shift] of Object.entries(p.exceptions || {})) {
            const saved = s.people[p.amoUserId]?.exceptions[date];
            if (!saved || ['type', 'a', 'b'].some((key) => saved[key] !== shift[key]))
              drafts[p.amoUserId + '|' + date] = shift;
          }
        }
      }
    }
  }

  async function refresh() {
    if (busy || signal.aborted) return;
    if (
      Object.keys(drafts).length &&
      !window.confirm('Загрузить сохранённые данные? Несохранённые правки будут потеряны.')
    )
      return;
    busy = viewport.inert = true;
    try {
      const data = await core.bootstrap();
      if (signal.aborted) return;
      applySnapshot(data);
      warning = '';
      needsReload = false;
      render();
    } catch (error) {
      if (!signal.aborted) {
        needsReload ||= [401, 403].includes(error.status);
        warning = coreMessage(error);
        render();
      }
    } finally {
      busy = viewport.inert = false;
    }
  }

  async function update(msg, path = 'config', config = configuration(s)) {
    if (busy || signal.aborted) return;
    if (needsReload || (path === 'config' && (snapshot.draft || Object.keys(drafts).length))) {
      if (dist) applySnapshot(snapshot);
      else {
        s = screenState(snapshot);
        view = s.preferences.view;
        compact = s.preferences.compact;
      }
      render();
      return toast(
        needsReload
          ? 'Сначала обновите данные.'
          : 'Сначала опубликуйте или сбросьте правки на вкладке «Календарь».',
      );
    }
    busy = viewport.inert = true;
    let saved = false;
    toast('Сохраняем…');
    try {
      const response = await core.save(path === 'reset' ? 'config' : path, snapshot.version, config);
      if (signal.aborted) return;
      if (!(response?.version > snapshot.version)) throw Error('version');
      saved = true;
      const next = await core.bootstrap();
      if (signal.aborted) return;
      applySnapshot(next);
      warning = '';
      render();
      toast(msg);
    } catch (error) {
      if (signal.aborted) return;
      needsReload =
        saved || [401, 403, 409].includes(error.status) || !error.status || error.status >= 500;
      warning =
        (saved
          ? 'Изменения сохранены. '
          : needsReload
            ? 'Проверьте состояние перед повтором. '
            : 'Не сохранено. ') + coreMessage(error);
      if (path === 'config') {
        applySnapshot(snapshot);
        view = s.preferences.view;
        compact = s.preferences.compact;
      }
      render();
      toast(warning);
    } finally {
      busy = viewport.inert = false;
    }
  }
  function toast(t) {
    $('toast').textContent = t;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => ($('toast').textContent = ''), 3600);
  }
  function modal(title, body, fn, ok = 'Сохранить', extra = '') {
    let m = $('modal');
    m.className = '';
    fill(
      m,
      '<form><div class="between"><h2>' +
        title +
        '</h2>' +
        B(
          '',
          () => {
            closeModal();
          },
          'x',
          'plain',
          'Закрыть',
        ) +
        '</div>' +
        body +
        '<div class="actions">' +
        extra +
        '<span class="grow"></span>' +
        B('Отмена', () => {
          closeModal();
        }) +
        '<button class="primary">' +
        ok +
        '</button></div></form>',
    );
    m.querySelector('form').onsubmit = (e) => {
      e.preventDefault();
      let f = new FormData(e.target);
      let msg = fn(Object.fromEntries(f), f);
      if (msg === false) return;
      m.close();
      update(msg);
    };
    if (!m.open) m.showModal();
  }
  function closeModal() {
    $('modal').close();
  }
  function person(p, sub = '') {
    let [bg, c] = colors[p.id % 10].split(':');
    return (
      '<div class="person" data-staff="' +
      p.id +
      '"><span class="avatar" style="background:' +
      bg +
      ';color:' +
      c +
      '">' +
      esc(
        p.name
          .split(' ')
          .map((v) => v[0])
          .join('')
          .slice(0, 2),
      ) +
      '</span><div><b>' +
      esc(p.name) +
      '</b><small>' +
      esc(sub) +
      '</small></div></div>'
    );
  }
  function shift(p, d) {
    return p.exceptions[d] || modelShift(workModel(p), d);
  }
  function active(p) {
    if (dist) return s.availability[p.id] === true;
    if (!p.calendar || p.fired) return false;
    let t = shift(p, s.date),
      prev = shift(p, add(s.date, -1));
    return !!(
      (t.type === 'work' && s.time >= t.a && (t.a > t.b || s.time < t.b)) ||
      (!p.exceptions[s.date] && prev.type === 'work' && prev.a > prev.b && s.time < prev.b)
    );
  }
  function status(p) {
    if (dist) {
      if (!s.installed) return 'Нет подключения';
      if (!Object.hasOwn(s.availability, p.id)) return 'Нет данных о смене';
      return active(p) ? 'На смене' : 'Вне смены или без графика';
    }
    if (p.fired) return 'Уволен';
    let t = shift(p, s.date);
    return !p.calendar
      ? 'Нет графика'
      : active(p)
        ? 'На смене'
        : t.type === 'work'
          ? 'Вне смены'
          : types[t.type];
  }
  const staff = () => Object.values(s.people).filter((p) => p.calendar && !p.fired),
    group = () => cur().group.map(member),
    count = (p, period = 'day') => cur().stats[p.id]?.[period] || 0;
  function assignedToday(o) {
    return Object.values(o.stats).reduce((n, m) => n + m.day, 0);
  }
  function cap(p) {
    return cur().plans[s.date]?.[p.id] ?? (p.period === 'day' ? p.limit : null);
  }
  function reason(p, simulate = false) {
    if (p.fired) return 'Уволен';
    if (!simulate && !cur().active) return 'Пауза';
    if (!p.enabled) return 'Отключён';
    if (cur().hours && (!cur().days.includes(dow(s.date)) || s.time < cur().a || s.time >= cur().b))
      return 'Вне графика отдела';
    if (cur().linked && !s.installed) return 'Нет подключения';
    if (cur().linked && !active(p)) return status(p);
    if (p.stage >= p.max) return 'Лимит этапа';
    if (cap(p) != null && count(p) >= cap(p)) return 'Лимит дня';
    if (p.period !== 'day' && count(p, p.period) >= p.limit) return 'Лимит периода';
    return '';
  }
  function next() {
    for (let k = 0; k < cur().group.length; k++) {
      let i = (cur().cursor + k) % cur().group.length;
      if (!reason(group()[i])) return i;
    }
    return -1;
  }
  const table = (head, rows, cls = '') =>
      '<div class="scroll"><table class="' +
      cls +
      '"><thead><tr>' +
      head.map((h) => '<th>' + h + '</th>').join('') +
      '</tr></thead><tbody>' +
      rows.join('') +
      '</tbody></table></div>',
    tr = (a) => '<tr>' + a.map((v) => '<td>' + v + '</td>').join('') + '</tr>';
  let compact = s.preferences.compact,
    mode = 'plan',
    brush = 'work',
    drafts = {},
    filter = 'all',
    search = '',
    folded = false,
    held = false,
    selectedFilter = 'all';
  const sections = dist
    ? ['Сегодня', 'Планирование', 'Очередь', 'История', 'Правило группы']
    : ['Календарь', 'Сотрудники', 'Шаблоны'];
  let settingsOpen = false;
  function go(i) {
    if (dist) {
      openGroup(currentId, i);
      return;
    }
    tab = i;
    render();
  }
  function changePage(settings) {
    settingsOpen = settings;
    render();
    viewport.scrollTop = 0;
  }
  function appTabs() {
    return (
      '<nav aria-label="Вкладки виджета" class="tabs app-tabs">' +
      [
        ['Рабочая область', dist ? 'flow' : 'calendar'],
        ['Настройки', 'settings'],
      ]
        .map(([label, icon], i) =>
          B(label, () => changePage(!!i), icon, !!i === settingsOpen ? 'selected' : ''),
        )
        .join('') +
      '</nav>'
    );
  }
  function actionsBar() {
    if (needsReload) return '';
    if (!dist && (snapshot.draft || Object.keys(drafts).length)) return '';
    if (!dist)
      return B('Добавить сотрудника', () => openAmoPicker(), 'userplus', 'primary create-action');
    if (isList() && !snapshot.is_admin) return '';
    if (isList()) return B('Создать группу', () => startGroup(true), 'plus', 'primary create-action');
    return (
      B(cur().active ? 'Пауза' : 'Запустить', toggleGroup, cur().active ? 'pause' : 'play') +
      B('Симуляция', leadsDialog, 'eye', 'primary')
    );
  }
  function workspace() {
    if (isList()) return '<div class="inside">' + groupsHome() + '</div>';
    const navigation = sections
      .map((t, i) => B(t, () => go(i), '', tab === i ? 'selected' : ''))
      .join('');
    const page = dist
      ? [today, planning, queue, historyPage, distSettings][tab]
      : [calendar, employees, templates][tab];
    return (
      (dist ? groupNav() : '') +
      '<nav aria-label="Разделы" class="subtabs">' +
      navigation +
      '</nav><div class="inside">' +
      page() +
      '</div>'
    );
  }
  function prefChoice(key, label, choices) {
    return (
      '<select aria-label="' +
      label +
      '" data-change="' +
      key +
      '">' +
      opts(choices, s.preferences[key]) +
      '</select>'
    );
  }
  function preferences() {
    if (!dist)
      return (
        '<section class="panel pad"><h2>Календарь</h2>' +
        line(
          'Вид при открытии',
          'Выберите период, с которого начнётся работа.',
          prefChoice('view', 'Вид при открытии', { month: 'Месяц', week: 'Неделя' }),
        ) +
        line(
          'Компактные строки',
          'Уменьшить высоту строк в календаре.',
          sw(
            s.preferences.compact,
            () => {
              compact = s.preferences.compact = !s.preferences.compact;
              update('Вид календаря сохранён');
            },
            'Компактные строки',
          ),
        ) +
        '</section>'
      );
    return (
      '<section class="panel pad"><h2>Новые группы</h2>' +
      line(
        'Порядок выдачи',
        'Существующие группы сохранят свои правила.',
        prefChoice('order', 'Порядок выдачи', { old: 'Сначала старые', new: 'Сначала новые' }),
      ) +
      (s.installed
        ? line(
            'Учитывать смены по умолчанию',
            'Для каждой новой группы выбор можно изменить.',
            sw(
              s.preferences.linked,
              () => {
                s.preferences.linked = !s.preferences.linked;
                update('Правило для новых групп сохранено');
              },
              'Учитывать смены по умолчанию',
            ),
          )
        : '') +
      '</section>'
    );
  }
  function toggleShare() {
    s.installed = !s.installed;
    update(s.installed ? 'Доступ к сменам открыт' : 'Доступ к сменам закрыт');
  }
  function connection() {
    const count = s.groups.filter((g) => g.linked).length;
    let rows = '';
    if (!dist)
      rows += line(
        'Открыть доступ к сменам',
        'При отключении выдача в связанных группах остановится. Остальные группы продолжат работу.',
        sw(s.installed, toggleShare, 'Открыть доступ к сменам'),
      );
    if (!dist)
      rows += tip(
        'После открытия доступа включите учёт смен в нужных группах в «Распределении сделок».',
      );
    else if (!s.installed)
      rows += tip(
        'Для учёта смен разрешите доступ в настройках «Графика работы». Без подключения доступны независимые группы.',
      );
    if (dist && (s.installed || count)) {
      rows +=
        '<div class="rel-head"><h3>Учитывать смены в группах</h3><small>Подключено ' +
        count +
        ' из ' +
        s.groups.length +
        '</small></div>';
      rows += s.groups
        .map((g) =>
          line(
            esc(g.groupName),
            esc(g.pipeline) +
              ' → ' +
              esc(g.stageName) +
              (g.linked && !s.installed ? ' · выдача остановлена' : ''),
            !s.installed && !g.linked
              ? badge('Без смен', 'gray')
              : sw(g.linked, () => groupLink(g.id), 'Учитывать смены · ' + g.groupName),
          ),
        )
        .join('');
      rows += tip(
        'При включённом графике сделки получают только сотрудники на смене. Участие, часы выдачи и лимиты действуют в любом режиме.',
      );
    }
    return (
      '<section class="panel pad"><h2>Связь с виджетом «' +
      (dist ? 'График работы' : 'Распределение сделок') +
      '»</h2>' +
      rows +
      '</section>'
    );
  }
  function settingsPage() {
    return (
      '<div class="inside preferences">' +
      (snapshot.is_admin ? preferences() : '') +
      connection() +
      '</div>'
    );
  }
  function render() {
    const badgeHtml =
      dist && !settingsOpen && !isList()
        ? badge(cur().active ? 'Включено' : 'На паузе', cur().active ? 'green' : 'amber')
        : '';
    const heading =
      '<div class="row wrap"><div class="mark ' +
      kind +
      '">' +
      I(dist ? 'flow' : 'calendar') +
      '</div><h1>' +
      title +
      '</h1>' +
      (dist ? badge(modeName(), snapshot.mode === 'active' ? 'green' : 'gray') : '') +
      badgeHtml +
      '</div>';
    const clock = B(
      short(s.date) + ' · ' + esc(s.time) + ' · ' + esc(s.timezone),
      () => refresh(),
      'reset',
      'clock',
      'Обновить данные',
    );
    const head =
      '<header class="mast"><div class="between wrap">' +
      heading +
      clock +
      '</div><div class="between wrap tabline">' +
      appTabs() +
      '<div class="row wrap">' +
      (settingsOpen ? '' : actionsBar()) +
      '</div></div></header>';
    const notice =
      (warning
        ? '<div class="notice" role="alert">' +
          esc(warning) +
          ' ' +
          B('Обновить', () => refresh(), 'reset') +
          '</div>'
        : '') +
      (!dist && (snapshot.draft || Object.keys(drafts).length)
        ? '<p class="notice">' +
          (snapshot.draft ? 'В Core есть черновик. ' : '') +
          'Чтобы изменить другие настройки, опубликуйте или сбросьте правки в календаре. Распределение использует опубликованный график.</p>'
        : '');
    fill(
      $('root'),
      head +
        '<main class="main">' +
        notice +
        (settingsOpen ? settingsPage() : workspace()) +
        '<footer class="foot">' +
        I('info') +
        '<span>Данные аккаунта хранятся в Core. Для обновления нажмите на время вверху страницы.</span></footer></main>',
    );
    for (const el of ui.querySelectorAll('nav .selected')) el.setAttribute('aria-current', 'page');
    if (needsReload) {
      ui.querySelectorAll('main > :not([role=alert])').forEach((node) => {
        node.inert = true;
      });
    }
    if (settingsOpen) return;
    if (dist && !isList() && tab === 1) calcPlan();
    if (!dist && !tab) centerDay();
    const activeTab = ui.querySelector('.subtabs .selected');
    if (activeTab)
      activeTab.parentElement.scrollLeft = Math.max(
        0,
        activeTab.offsetLeft - activeTab.parentElement.clientWidth + activeTab.clientWidth + 16,
      );
  }

  function centerDay() {
    let t = ui.querySelector('.matrix th.now');
    if (!t) return;
    let box = $('board'),
      w = box.querySelector('th').offsetWidth,
      r = box.querySelector('th:last-child').offsetWidth;
    box.scrollLeft +=
      t.getBoundingClientRect().left -
      box.getBoundingClientRect().left -
      w -
      (box.clientWidth - w - r - t.offsetWidth) / 2;
  }

  function move(k) {
    if (!k) cal = s.date;
    else if (view === 'week') cal = add(cal, 7 * k);
    else {
      let d = new Date(cal);
      d.setUTCDate(1);
      d.setUTCMonth(d.getUTCMonth() + k);
      cal = iso(d);
    }
    render();
  }
  const signs = { vac: '🌴', sick: '🤒', trip: '✈️' },
    hours = (t) => {
      if (t.type !== 'work') return 0;
      let min = (x) => +x.slice(0, 2) * 60 + +x.slice(3);
      return ((min(t.b) - min(t.a) + 1440) % 1440) / 60;
    };
  function proposed(p, d) {
    return drafts[p.id + '|' + d] || shift(p, d);
  }
  function mark(p, d) {
    let k = p.id + '|' + d,
      t = proposed(p, d),
      base = shift({ ...p, exceptions: {} }, d),
      label = t.type === 'work' ? t.a + '–' + t.b : types[t.type],
      diff = hours(t) - hours(base);
    let symbol =
      t.type === 'work'
        ? t.a === base.a && t.b === base.b
          ? '<i class="standard"></i>'
          : '<span class="' +
            (diff > 0 ? 'more' : diff < 0 ? 'less' : '') +
            '">' +
            t.a +
            '<br>' +
            t.b +
            '</span>'
        : signs[t.type]
          ? '<em class="' + t.type + '">' + signs[t.type] + '</em>'
          : '';
    return (
      '<td class="' +
      dayClass(d) +
      ' ' +
      t.type +
      (drafts[k] ? ' draft' : '') +
      '"><button class="cell" data-k="' +
      k +
      '" title="' +
      esc(p.name + ', ' + fmt(d) + ' · ' + label) +
      '" aria-label="' +
      esc(p.name + ', ' + fmt(d) + ' · ' + label) +
      '">' +
      symbol +
      '</button></td>'
    );
  }
  function dayClass(d) {
    return (d === s.date ? 'now ' : '') + (dow(d) >= 5 ? 'weekend ' : '') + (dow(d) === 0 ? 'mon' : '');
  }
  function painted(k) {
    let [i, d] = k.split('|'),
      p = s.people[+i],
      t = workModel(p);
    if (!t.cycle && t.uniform === false && t.byDay?.[dow(d)]) t = t.byDay[dow(d)];
    drafts[k] = brush === 'work' ? { type: 'work', a: t.a, b: t.b } : { type: brush };
  }
  function refreshBoard() {
    let x = $('board')?.scrollLeft,
      y = $('board')?.scrollTop;
    render();
    if ($('board')) {
      $('board').scrollLeft = x || 0;
      $('board').scrollTop = y || 0;
    }
  }
  function changeMode(m) {
    if (m === 'plan' && (snapshot.draft || Object.keys(drafts).length))
      return toast('Сначала опубликуйте или сбросьте правки');
    mode = m;
    refreshBoard();
  }
  function publish(path) {
    const config = configuration(structuredClone(s));
    const index = new Map(config.people.map((p) => [p.amoUserId, p]));
    for (const [k, t] of Object.entries(drafts)) {
      const [id, d] = k.split('|');
      index.get(+id).exceptions[d] = t;
    }
    update(path === 'draft' ? 'Черновик сохранён' : 'График опубликован', path, config);
  }
  function resetDraft() {
    if (snapshot.draft) {
      if (window.confirm('Удалить сохранённый черновик графика?'))
        update('Черновик удалён', 'reset', snapshot.config);
    } else {
      drafts = {};
      refreshBoard();
    }
  }
  ui.addEventListener('click', (e) => {
    let el = e.target.closest('[data-k]');
    if (!el) return;
    let [i, d] = el.dataset.k.split('|');
    if (mode === 'plan') editShift(+i, d);
    else if (!e.detail) {
      painted(el.dataset.k);
      refreshBoard();
    }
  });
  function paintCell(el) {
    painted(el.dataset.k);
    el.parentElement.classList.add('draft');
    el.innerHTML = signs[brush] || (brush === 'work' ? '<i class="standard"></i>' : '—');
  }
  ui.addEventListener('pointerdown', (e) => {
    let el = e.target.closest('[data-k]');
    if (!el || mode !== 'edit' || e.button !== 0) return;
    held = true;
    paintCell(el);
  });
  ui.addEventListener('pointerover', (e) => {
    let el = e.target.closest('[data-k]');
    if (held && el) paintCell(el);
  });
  for (let ev of ['pointerup', 'pointercancel'])
    window.addEventListener(
      ev,
      () => {
        if (held) {
          held = false;
          refreshBoard();
        }
      },
      { signal },
    );
  function setSearch(v) {
    search = v;
    let pos = $('board').scrollLeft;
    fill($('board'), matrix());
    $('board').scrollLeft = pos;
  }
  function visibleStaff() {
    return listStaff().filter(
      (p) =>
        findPerson(p, search) &&
        (filter === 'all' || (filter === 'work' ? worksToday(p) : absentToday(p))),
    );
  }
  function matrix() {
    let first = view === 'week' ? week(cal) : cal.slice(0, 8) + '01',
      ds = Array.from(
        {
          length:
            view === 'week' ? 7 : new Date(Date.UTC(+cal.slice(0, 4), +cal.slice(5, 7), 0)).getUTCDate(),
        },
        (_, i) => add(first, i),
      ),
      ps = visibleStaff();
    let rows = ps.map((p) => {
      let data = ds.map((d) => proposed(p, d)),
        norm = ds.map((d) => shift({ ...p, exceptions: {} }, d)),
        work = data.filter((t) => t.type === 'work').length,
        off = data.filter((t) => t.type === 'off').length,
        abs = data.length - work - off,
        H = Math.round(data.reduce((n, t) => n + hours(t), 0)),
        N = Math.round(norm.reduce((n, t) => n + hours(t), 0)),
        over = data.reduce((n, t, i) => n + Math.max(0, hours(t) - hours(norm[i])), 0);
      let stat = (l, v, c = '') =>
        '<div class="between ' + c + '"><span><i class="dot"></i>' + l + '</span><b>' + v + '</b></div>';
      return (
        '<tr><td>' +
        B(
          person(p, details(p).position).replace(
            '</small>',
            '</small><small>' + H + ' / ' + N + ' ч</small>',
          ),
          () => {
            editPerson(p.id);
          },
          '',
          'name plain',
        ) +
        '</td>' +
        ds.map((d) => mark(p, d)).join('') +
        '<td class="counts">' +
        stat('Рабочих', work + ' дн · ' + H + ' ч', 'total') +
        stat('Отсутствий', abs + ' дн') +
        (over
          ? stat('Переработка', '+' + Math.round(over) + ' ч', 'more')
          : stat('Выходных', off + ' дн')) +
        '</td></tr>'
      );
    });
    return (
      `<table class="matrix ${compact ? 'compact' : ''}" style="width:max(100%, calc(var(--employee) + var(--stat) + ${ds.length * 44}px))"><thead><tr><th>Сотрудник</th>${ds.map((d) => '<th class="' + dayClass(d) + '"><b>' + Number(d.slice(-2)) + '</b><small>' + days[dow(d)] + '</small></th>').join('')}<th>Статистика ${view === 'week' ? 'недели' : 'месяца'}</th></tr></thead><tbody>
<tr class="group"><td>${B(
        'Сотрудники · ' + ps.length,
        () => {
          folded = !folded;
          refreshBoard();
        },
        folded ? 'right' : 'down',
        'plain mini',
      )}</td><td colspan="${ds.length}"></td><td></td></tr>${folded ? '' : rows.join('')}</tbody><tfoot><tr><td>Покрытие по дням<small>сколько человек работает</small></td>${ds
        .map((d) => {
          let n = listStaff().filter((p) => ['work', 'trip'].includes(proposed(p, d).type)).length;
          return (
            '<td class="' +
            (dow(d) > 4 ? 'holiday' : n < Math.ceil(listStaff().length / 2) ? 'low' : '') +
            '">' +
            n +
            '</td>'
          );
        })
        .join('')}<td></td></tr></tfoot></table>` +
      (!ps.length ? '<div class="empty">Нет сотрудников с такими условиями</div>' : '')
    );
  }
  const monthNames = [
    'Январь',
    'Февраль',
    'Март',
    'Апрель',
    'Май',
    'Июнь',
    'Июль',
    'Август',
    'Сентябрь',
    'Октябрь',
    'Ноябрь',
    'Декабрь',
  ];
  function monthDropdown(label, date, forPreview = false) {
    const id = forPreview ? 'previewMonths' : 'calendarMonths';
    const button = B(
      esc(label) + I('down'),
      (e) => openMonths(e.currentTarget, date, forPreview),
      forPreview ? '' : 'calendar',
      'monthlabel',
      'Выбрать месяц · ' + label,
    );
    return (
      '<span class="month-control">' +
      button.replace(
        'type="button"',
        'type="button" aria-haspopup="dialog" aria-expanded="false" aria-controls="' + id + '"',
      ) +
      '<div id="' +
      id +
      '" class="months-panel" popover="auto" role="dialog" aria-label="Выбор месяца"></div></span>'
    );
  }
  function openMonths(trigger, date, forPreview) {
    const menu = trigger.nextElementSibling;
    if (menu.matches(':popover-open')) {
      menu.hidePopover();
      return;
    }
    let year = Number(date.slice(0, 4));
    const selected = +date.slice(5, 7) - 1;
    const choose = (index) => {
      const first = String(year).padStart(4, '0') + '-' + String(index + 1).padStart(2, '0') + '-01';
      menu.hidePopover();
      if (forPreview) {
        ed.month = first;
        preview();
      } else {
        cal = first;
        render();
        if (view === 'month' && cal.slice(0, 7) !== s.date.slice(0, 7)) $('board').scrollLeft = 0;
      }
      $(forPreview ? 'previewMonths' : 'calendarMonths')?.previousElementSibling?.focus({
        preventScroll: true,
      });
    };
    function yearStep(delta) {
      year = Math.max(1, Math.min(9999, year + delta));
      draw();
      menu.querySelectorAll('.month-year button')[delta === 1 ? 1 : 0].focus({ preventScroll: true });
    }
    function draw() {
      fill(
        menu,
        '<div class="between month-year">' +
          B('', () => yearStep(-1), 'left', 'mini plain', 'Предыдущий год') +
          '<b aria-live="polite">' +
          year +
          '</b>' +
          B('', () => yearStep(1), 'right', 'mini plain', 'Следующий год') +
          '</div><div class="months-grid">' +
          monthNames
            .map((name, index) =>
              B(
                name,
                () => choose(index),
                '',
                year === +date.slice(0, 4) && index === selected ? 'current' : '',
              ),
            )
            .join('') +
          '</div>',
      );
      menu.querySelector('.current')?.setAttribute('aria-current', 'date');
    }
    function align() {
      if (!menu.isConnected || !menu.matches(':popover-open')) return;
      const box = trigger.getBoundingClientRect();
      const top = box.bottom + 6;
      const height = menu.offsetHeight;
      const y =
        top + height > window.innerHeight - 10 && box.top > height + 10 ? box.top - height - 6 : top;
      menu.style.top = Math.max(8, Math.min(window.innerHeight - height - 8, y)) + 'px';
      menu.style.left = Math.max(8, Math.min(innerWidth - menu.offsetWidth - 8, box.left)) + 'px';
    }
    draw();
    menu.showPopover({ source: trigger });
    trigger.setAttribute('aria-expanded', 'true');
    align();
    const controls = new AbortController();
    const options = { signal: controls.signal };
    const detach = () => {
      trigger.setAttribute('aria-expanded', 'false');
      controls.abort();
    };
    menu.addEventListener(
      'beforetoggle',
      (e) => {
        if (e.newState === 'closed') detach();
      },
      options,
    );
    menu.addEventListener(
      'keydown',
      (e) => {
        if (e.key === 'Escape') {
          e.preventDefault();
          menu.hidePopover();
          trigger.focus({ preventScroll: true });
          return;
        }
        const delta = { ArrowUp: -3, ArrowDown: 3, ArrowLeft: -1, ArrowRight: 1 }[e.key];
        if (!delta) return;
        const buttons = Array.from(menu.querySelectorAll('.months-grid button'));
        const index = buttons.indexOf(e.target);
        if (index === -1) return;
        e.preventDefault();
        buttons[(index + delta + 12) % 12].focus();
      },
      options,
    );
    ui.addEventListener('scroll', align, { ...options, capture: true });
    window.addEventListener('resize', align, options);
    const monitor = new MutationObserver(() => {
      if (!menu.isConnected) detach();
    });
    monitor.observe(ui, { subtree: true, childList: true });
    signal.addEventListener('abort', detach, options);
    controls.signal.addEventListener('abort', () => monitor.disconnect(), { once: true });
    (menu.querySelector('.current') || menu.querySelector('.months-grid button')).focus({
      preventScroll: true,
    });
  }

  function calendar() {
    let month = new Date(cal).toLocaleDateString('ru', { month: 'long', timeZone: 'UTC' }),
      ds = week(cal),
      title =
        view === 'week'
          ? short(ds) + ' – ' + short(add(ds, 6))
          : month[0].toUpperCase() + month.slice(1) + ' ' + cal.slice(0, 4),
      n = Object.keys(drafts).length,
      working = listStaff().filter(worksToday).length;
    let chip = (id, t, count) =>
      B(
        t + ' <b>' + count + '</b>',
        () => {
          filter = id;
          refreshBoard();
        },
        '',
        'chip ' + (filter === id ? 'picked' : ''),
      );
    return `<section class="panel controls"><div class="between wrap controlrow"><div class="row wrap tight">${B(
      '',
      () => {
        move(-1);
      },
      'left',
      'mini',
      'Назад',
    )}${monthDropdown(title, cal)}${B(
      '',
      () => {
        move(1);
      },
      'right',
      'mini',
      'Вперёд',
    )}</div>
<div class="row wrap"><div class="seg">${
      B(
        'Неделя',
        () => {
          view = 'week';
          render();
        },
        '',
        view === 'week' ? 'chosen' : '',
      ) +
      B(
        'Месяц',
        () => {
          view = 'month';
          render();
        },
        '',
        view === 'month' ? 'chosen' : '',
      )
    }</div><div class="seg modes">${
      B(
        'План',
        () => {
          changeMode('plan');
        },
        'eye',
        mode === 'plan' ? 'chosen' : '',
      ) +
      B(
        'Правка',
        () => {
          changeMode('edit');
        },
        'edit',
        mode === 'edit' ? 'chosen' : '',
      )
    }</div>${
      mode === 'plan'
        ? B(
            'Изменить смены',
            () => {
              editShift(staff()[0]?.id, s.date, true);
            },
            'calendar',
            'mini',
          )
        : n || snapshot.draft
          ? B('Сбросить правки', resetDraft, 'reset', 'mini amber') +
            B('Сохранить черновик', () => publish('draft'), 'check', 'mini') +
            B(
              'Опубликовать · ' + n,
              () => {
                publish('publish');
              },
              'send',
              'primary',
            )
          : ''
    }</div></div>
<div class="row wrap filters"><label class="search">${I('search')}<input type="search" value="${esc(search)}" data-input="calendar" placeholder="Поиск по имени"></label>${chip('all', 'Все', listStaff().length) + chip('work', 'Работают сегодня', working) + chip('abs', 'Отсутствуют', listStaff().filter(absentToday).length)}<div class="grow"></div><div class="seg">${
      B(
        'Активные · ' + staff().length,
        () => {
          archived = false;
          filter = 'all';
          refreshBoard();
        },
        '',
        !archived ? 'chosen' : '',
      ) +
      B(
        'Уволенные · ' + Object.values(s.people).filter((p) => p.calendar && p.fired).length,
        () => {
          archived = true;
          filter = 'all';
          refreshBoard();
        },
        '',
        archived ? 'chosen' : '',
      )
    }</div>${
      B('Сегодня', () => {
        move(0);
      }) +
      B(
        '',
        () => {
          compact = !compact;
          refreshBoard();
        },
        'compact',
        compact ? 'picked' : '',
        'Плотность строк',
      )
    }</div>
${
  mode === 'edit'
    ? '<div class="row wrap brushes"><b>Кисть</b>' +
      Object.entries(types)
        .map(([k, t]) =>
          B(
            '<i class="sw ' + k + '"></i>' + t,
            () => {
              brush = k;
              refreshBoard();
            },
            '',
            'mini ' + (brush === k ? 'picked' : ''),
          ),
        )
        .join('') +
      '<small>Проведите по ячейкам</small></div>'
    : ''
}</section>
<section class="panel timetable"><div id="board">${matrix()}</div>
<div class="legend"><span><i class="standard"></i>Смена по норме</span><span><b>08:00</b>Другое время</span><span><b class="more">10:00</b>Переработка</span><span><b class="less">10:00</b>Недоработка</span>${['vac', 'sick', 'trip', 'off'].map((k) => '<span><i class="sw ' + k + '"></i>' + types[k] + '</span>').join('')}</div></section>`;
  }

  function times(a, b) {
    return (
      '<div class="grid">' +
      field('Начало', inp('a', a, 'time')) +
      field('Окончание', inp('b', b, 'time')) +
      '</div>'
    );
  }
  function errorMsg(t) {
    let e = $('modal').querySelector('form .error');
    if (!e) {
      e = document.createElement('p');
      e.className = 'error danger';
      $('modal').querySelector('.actions').before(e);
    }
    e.textContent = t;
    return false;
  }
  function editShift(id, d, multi = false) {
    let p = s.people[id];
    if (!p) return openAmoPicker();
    let t = shift(p, d);
    modal(
      multi ? 'Изменить смены' : 'Смена · ' + fmt(d),
      (multi
        ? field(
            'Сотрудник',
            sel(
              'person',
              { ...Object.fromEntries(staff().map((x) => [x.id, x.name])), all: 'Все сотрудники' },
              p.id,
            ),
          )
        : person(p, days[dow(d)] + ', ' + fmt(d))) +
        '<div class="grid">' +
        field('С даты', inp('from', d, 'date')) +
        field('По дату включительно', inp('to', d, 'date')) +
        '</div>' +
        field('Тип дня', sel('type', { ...types, base: 'По шаблону' }, t.type)) +
        '<div id="shiftTimes">' +
        times(t.a || '09:00', t.b || '18:00') +
        '<small>Если окончание раньше начала, смена закончится на следующий день.</small></div>' +
        tip('Изменения сразу учитываются в распределении при подключённом графике.'),
      (v) => {
        if (v.to < v.from || Date.parse(v.to) - Date.parse(v.from) > 365 * 86400000)
          return errorMsg('Выберите период от 1 до 366 дней.');
        if (v.type === 'work' && v.a === v.b)
          return errorMsg('Укажите разное время начала и окончания.');
        for (let x of v.person === 'all' ? staff() : [s.people[v.person ?? id]])
          for (let k = v.from; k <= v.to; k = add(k, 1)) {
            if (v.type === 'base') delete x.exceptions[k];
            else x.exceptions[k] = { type: v.type, a: v.a, b: v.b };
          }
        return 'График обновлён';
      },
    );
    let el = $('modal').querySelector('[name=type]');
    el.onchange = () => ($('shiftTimes').hidden = el.value !== 'work');
    el.onchange();
  }
  const roleNames = { employee: 'Сотрудник', admin: 'Администратор', owner: 'Владелец' },
    weekdays = ['Понедельник', 'Вторник', 'Среда', 'Четверг', 'Пятница', 'Суббота', 'Воскресенье'];
  let directoryQuery = '',
    roleFilter = '',
    stateFilter = '',
    sortField = 'id',
    direction = 1,
    archived = false,
    ed;
  const baseWeek = () => ({
    name: 'Пятидневка',
    cycle: false,
    days: [0, 1, 2, 3, 4],
    a: '09:00',
    b: '18:00',
    anchor: s.date,
    on: 2,
    off: 2,
    uniform: true,
    byDay: {},
  });
  function details(p) {
    return {
      position: '',
      phone: '',
      fired: false,
      ...p,
    };
  }
  const workModel = (p) => p.personal || s.templates[p.template] || baseWeek();
  function modelShift(t, d) {
    let day = dow(d),
      on = t.on || 2,
      off = t.off || 2,
      n = on + off;
    let work = t.cycle
      ? ((((Date.parse(d) - Date.parse(t.anchor)) / 86400000) % n) + n) % n < on
      : t.days.includes(day);
    let x = (!t.cycle && t.uniform === false && t.byDay?.[day]) || t;
    return work ? { type: 'work', a: x.a, b: x.b } : { type: 'off' };
  }
  function describe(t) {
    return t.cycle
      ? (t.on || 2) + '/' + (t.off || 2) + ' · ' + t.a + '–' + t.b
      : t.days.length +
          '/' +
          (7 - t.days.length) +
          ' · ' +
          (t.uniform === false ? 'По дням' : t.a + '–' + t.b);
  }
  function findPerson(p, q) {
    let x = details(p);
    return [x.name, x.position, x.phone, x.amoUserId]
      .join(' ')
      .toLowerCase()
      .includes(q.toLowerCase().trim());
  }
  function listStaff() {
    return Object.values(s.people).filter((p) => p.calendar && !!p.fired === archived);
  }
  const worksToday = (p) => ['work', 'trip'].includes(proposed(p, s.date).type),
    absentToday = (p) => ['vac', 'sick'].includes(proposed(p, s.date).type);
  function employees() {
    return (
      `<div class="between wrap peoplehead"><div><h2>Сотрудники · ${Object.keys(s.people).length}</h2><small>В рабочем графике ${staff().length} из ${Object.keys(s.people).length}</small></div><div class="row wrap"><label class="search">${I('search')}<input type="search" value="${esc(directoryQuery)}" placeholder="Имя или ID" data-input="employees"></label><select aria-label="Роль" data-change="role">${opts({ '': 'Все роли', ...roleNames }, roleFilter)}</select><select aria-label="Статус" data-change="status">${opts({ '': 'Все статусы', yes: 'В графике', no: 'Вне графика', fired: 'Уволенные' }, stateFilter)}</select></div></div><div class="panel directory" id="directory">${directory()}</div>` +
      tip(
        'Переключатель «Активен» управляет видимостью в графике. Нажмите на сотрудника, чтобы изменить его расписание, профиль или отсутствие.',
      )
    );
  }
  function refreshDirectory() {
    fill($('directory'), directory());
  }
  function sortDir(k) {
    direction = sortField === k ? -direction : 1;
    sortField = k;
    refreshDirectory();
  }
  function directory() {
    let ps = Object.values(s.people)
      .map(details)
      .filter(
        (p) =>
          findPerson(p, directoryQuery) &&
          (!roleFilter || p.role === roleFilter) &&
          (!stateFilter || (p.fired ? 'fired' : p.calendar ? 'yes' : 'no') === stateFilter),
      );
    if (sortField !== 'id')
      ps.sort((a, b) => String(a[sortField]).localeCompare(String(b[sortField]), 'ru') * direction);
    let head = (t, k) =>
      B(
        t,
        () => {
          sortDir(k);
        },
        sortField === k && direction === 1 ? 'up' : 'down',
        'plain mini',
      );
    return (
      table(
        [
          head('Сотрудник', 'name'),
          head('Роль', 'role'),
          head('Должность', 'position'),
          'Рабочий шаблон',
          'Статус',
          'Активен',
          '',
        ],
        ps.map((p) =>
          tr([
            B(
              person(p, identity(p)),
              () => {
                editPerson(p.id);
              },
              '',
              'plain name',
            ),
            roleNames[p.role],
            esc(p.position || '—'),
            B(
              esc(p.personal ? 'Индивидуальный' : workModel(p).name),
              () => {
                editPerson(p.id);
              },
              '',
              'link plain',
            ) +
              '<br><small>' +
              describe(workModel(p)) +
              '</small>',
            badge(
              p.fired ? 'Уволен' : p.calendar ? 'В графике' : 'Вне графика',
              p.fired ? 'red' : p.calendar ? 'green' : 'gray',
            ),
            p.fired
              ? '—'
              : sw(
                  p.calendar,
                  () => {
                    toggleCalendar(p.id);
                  },
                  'Активен · ' + p.name,
                ),
            B(
              '',
              () => {
                editPerson(p.id, 'profile');
              },
              'edit',
              'plain',
              'Профиль · ' + p.name,
            ),
          ]),
        ),
      ) + (ps.length ? '' : '<div class="empty">Сотрудники не найдены</div>')
    );
  }
  function toggleCalendar(id) {
    let p = s.people[id];
    if (p.fired) return;
    p.calendar = !p.calendar;
    if (p.calendar && !p.personal && !s.templates[p.template]) p.personal = baseWeek();
    update(p.calendar ? 'Сотрудник добавлен в график' : 'Сотрудник скрыт из графика. Шаблон сохранён');
  }
  let userRequest;
  function cancelUsers() {
    userRequest?.abort();
    userRequest = null;
  }
  signal.addEventListener('abort', cancelUsers, { once: true });
  $('modal').addEventListener('close', () => {
    if (!$('modal').open) {
      cancelUsers();
      if ($('modal').classList.contains('amo-picker')) $('modal').replaceChildren();
    }
  });
  function selectAmoUser(user, existing) {
    if (existing?.fired) return;
    const p = crmProfile(user, existing);
    if (dist) {
      const o = cur();
      if (o.group.includes(p.id)) return;
      s.people[p.id] = p;
      o.members[p.id] ??= groupDefaults();
      o.members[p.id].enabled = true;
      o.group.push(p.id);
      closeModal();
      update(p.name + ' добавлен в группу');
      return;
    }
    if (existing?.calendar) return;
    editPerson(p.id, 'schedule', true, p);
  }
  function showAmoUsers(container, users) {
    const byId = s.people;
    fill(
      container,
      '<label class="search">' +
        I('search') +
        '<input type="search" aria-label="Поиск в amoCRM" placeholder="Имя или ID"></label>' +
        '<div class="between pickhead"><h3>Сотрудники amoCRM</h3><small role="status"></small></div>' +
        '<div class="picks"></div>',
    );
    const input = container.querySelector('input');
    const list = container.querySelector('.picks');
    const count = container.querySelector('.pickhead small');
    function filterUsers() {
      const q = input.value.trim().toLocaleLowerCase('ru');
      const match = users.filter((u) => [u.name, u.id].join(' ').toLocaleLowerCase('ru').includes(q));
      count.textContent = match.length + ' из ' + users.length;
      fill(
        list,
        match
          .map((user) => {
            const existing = byId[user.id];
            const row = person(user, 'ID ' + user.id);
            const assigned = dist ? cur().group.includes(existing?.id) : existing?.calendar;
            if (assigned || existing?.fired) {
              return (
                '<div class="pickrow already">' +
                row +
                badge(existing.fired ? 'В архиве' : dist ? 'В группе' : 'В графике', 'gray') +
                '</div>'
              );
            }
            return B(
              row + I(dist ? 'plus' : 'right'),
              () => selectAmoUser(user, existing),
              '',
              'pickrow',
              'Выбрать · ' + user.name + ' · ' + user.id,
            );
          })
          .join('') ||
          '<div class="empty">' +
            (users.length ? 'Сотрудники не найдены' : 'В аккаунте нет активных сотрудников') +
            '</div>',
      );
    }
    input.addEventListener('input', filterUsers);
    filterUsers();
    input.focus({ preventScroll: true });
  }
  async function openAmoPicker() {
    cancelUsers();
    const request = new AbortController();
    userRequest = request;
    openDesk(
      'picker amo-picker',
      '<div class="deskhead"><div><h2>Добавить сотрудника</h2>' +
        '<small>' +
        (dist
          ? 'В группу «' + esc(cur().groupName) + '»'
          : 'Выберите пользователя текущего аккаунта amoCRM') +
        '</small></div>' +
        B('', closeModal, 'x', 'plain', 'Закрыть') +
        '</div><div class="deskbody" id="amoPicker">' +
        '<p class="empty" role="status">Загружаем сотрудников…</p></div>' +
        '<div class="deskfoot"><small>' +
        (dist
          ? 'Нажмите на сотрудника, чтобы добавить его в группу.'
          : 'Смены сохранятся для этого аккаунта.') +
        '</small>' +
        B('Отмена', closeModal) +
        '</div>',
    );
    const container = $('amoPicker');
    const current = () => request === userRequest && container.isConnected && $('modal').open;
    const timer = setTimeout(() => request.abort(), 20000);
    try {
      const users = await core.users(request.signal);
      if (current()) showAmoUsers(container, users);
    } catch (error) {
      if (!current()) return;
      const message =
        error.status === 403
          ? 'Список сотрудников доступен администратору amoCRM. Проверьте права аккаунта.'
          : error.status === 401
            ? 'Обновите страницу amoCRM и войдите в аккаунт снова.'
            : error.status === 429
              ? 'Слишком много запросов. Попробуйте через минуту.'
              : 'Не удалось загрузить сотрудников amoCRM. Проверьте подключение и повторите попытку.';
      fill(
        container,
        '<div class="notice" role="alert">' +
          message +
          '</div>' +
          B('Повторить', openAmoPicker, 'reset'),
      );
    } finally {
      clearTimeout(timer);
      if (userRequest === request) userRequest = null;
    }
  }
  function identity(p) {
    return 'amoCRM · ID ' + p.amoUserId;
  }

  function openDesk(cls, html) {
    let m = $('modal');
    m.className = 'desk ' + cls;
    fill(m, html);
    if (!m.open) m.showModal();
  }
  function normalModel(t) {
    return structuredClone({ ...baseWeek(), ...t, byDay: t.byDay || {} });
  }
  function editPerson(id, pane = 'schedule', activate = false, source = s.people[id]) {
    let p = structuredClone(details(source));
    if (activate) p.calendar = true;
    ed = {
      p,
      pane,
      t: normalModel(workModel(p)),
      month: s.date.slice(0, 8) + '01',
      custom: !!p.personal || !s.templates[p.template],
      activate,
    };
    drawEditor();
  }
  function editTemplate(id) {
    ed = {
      tid: id,
      t: id < 0 ? { ...baseWeek(), name: '' } : normalModel(s.templates[id]),
      month: s.date.slice(0, 8) + '01',
      pane: 'schedule',
    };
    drawEditor();
  }
  function switchPane(k) {
    ed.pane = k;
    drawEditor();
  }
  function drawEditor(keep = false) {
    let { p, pane, tid } = ed,
      m = $('modal'),
      y = keep ? m.querySelector('.deskbody')?.scrollTop || 0 : 0;
    let head = p
      ? person(p, identity(p))
      : '<h2>' + (tid < 0 ? 'Создать шаблон' : 'Редактировать шаблон') + '</h2>';
    let tabs = p
      ? '<div class="ptabs">' +
        ['График', 'Профиль', 'Отсутствия', 'Статус']
          .map((v, i) => {
            let k = ['schedule', 'profile', 'away', 'status'][i];
            return B(
              v,
              () => {
                switchPane(k);
              },
              '',
              pane === k ? 'active' : '',
            );
          })
          .join('') +
        '</div>'
      : '';
    let body =
      pane === 'schedule'
        ? scheduleForm()
        : pane === 'profile'
          ? profileForm()
          : pane === 'away'
            ? absenceForm()
            : statusForm();
    openDesk(
      'employee',
      `<div class="deskhead">${head}${B(
        '',
        () => {
          closeModal();
        },
        'x',
        'plain',
        'Закрыть',
      )}</div>${tabs}<div class="deskbody">${body}</div><div class="deskfoot"><small id="deskmsg">${p ? 'Изменения сохраняются вместе.' : 'Общий шаблон для сотрудников отдела'}</small><div class="row">${
        B('Отмена', () => {
          closeModal();
        }) +
        B(
          ed.activate ? 'Добавить в график' : 'Сохранить',
          () => {
            commitEditor();
          },
          'check',
          'primary',
        )
      }</div></div>`,
    );
    m.querySelector('.deskbody').scrollTop = y;
  }
  function valField(label, obj, key, v, type = 'text', attrs = '') {
    return field(
      label,
      inp(key, v || '', type, 'data-input="editor" data-object="' + obj + '" ' + attrs),
    );
  }
  function profileForm() {
    let p = ed.p;
    return (
      '<section><h3>Профиль сотрудника</h3><div class="grid">' +
      field('Имя в amoCRM', '<input readonly value="' + esc(p.name) + '">') +
      field('ID пользователя', '<input readonly value="' + esc(p.amoUserId) + '">') +
      valField(
        'Должность',
        'p',
        'position',
        p.position,
        'text',
        'maxlength="45" placeholder="Не указана"',
      ) +
      field('Роль в amoCRM', '<input readonly value="' + esc(roleNames[p.role]) + '">') +
      valField('Телефон', 'p', 'phone', p.phone, 'tel', 'maxlength="30"') +
      '</div><small>Эти данные используются только в графике. Профиль amoCRM не изменится.</small></section>'
    );
  }
  function statusForm() {
    let p = ed.p;
    return (
      '<section><h3>Статус сотрудника</h3>' +
      line(
        'Активен в графике',
        'Управляет показом сотрудника в календаре.',
        p.fired
          ? '—'
          : sw(
              p.calendar,
              () => {
                ed.p.calendar = !ed.p.calendar;
                drawEditor(true);
              },
              'Активен в графике',
            ),
      ) +
      line(
        p.fired ? 'Уволен' : 'Работает в отделе',
        'Уволенные видны в архиве и не получают сделки в группах с учётом смен.',
        B(
          p.fired ? 'Восстановить' : 'Уволить',
          () => {
            ed.p.fired = !ed.p.fired;
            drawEditor(true);
          },
          '',
          'mini',
        ),
      ) +
      '</section>'
    );
  }
  function absenceForm() {
    let p = ed.p,
      arr = Object.entries(p.exceptions)
        .filter(([, v]) => signs[v.type])
        .sort(([a], [b]) => a.localeCompare(b)),
      groups = [];
    for (let [d, v] of arr) {
      let prev = groups.at(-1);
      if (prev && prev.type === v.type && add(prev.to, 1) === d) prev.to = d;
      else groups.push({ from: d, to: d, type: v.type });
    }
    return (
      '<section><h3>Запланировать отсутствие</h3>' +
      field(
        'Причина',
        sel('awayType', { vac: 'Отпуск', sick: 'Больничный', trip: 'Командировка' }, 'vac'),
      ) +
      '<div class="grid">' +
      field('С даты', inp('startAt', s.date, 'date')) +
      field('По дату включительно', inp('endAt', s.date, 'date')) +
      '</div>' +
      B(
        'Добавить период',
        () => {
          addAway();
        },
        'plus',
      ) +
      '</section><section><h3>Отсутствия · ' +
      arr.length +
      ' дн.</h3>' +
      (groups
        .map((g) =>
          line(
            signs[g.type] + ' ' + types[g.type],
            fmt(g.from, { year: 'numeric' }) +
              (g.to !== g.from ? ' — ' + fmt(g.to, { year: 'numeric' }) : ''),
            B(
              '',
              () => {
                dropAway(g.from, g.to);
              },
              'x',
              'plain',
              'Удалить период',
            ),
          ),
        )
        .join('') || '<small>Пока нет запланированных отсутствий</small>') +
      '</section>'
    );
  }
  function addAway() {
    let value = (k) => $('modal').querySelector('[name=' + k + ']').value,
      a = value('startAt'),
      b = value('endAt');
    if (!a || !b || b < a || Date.parse(b) - Date.parse(a) > 365 * 86400000)
      return warn('Проверьте даты периода');
    for (let d = a; d <= b; d = add(d, 1)) ed.p.exceptions[d] = { type: value('awayType') };
    drawEditor(true);
  }
  function dropAway(a, b) {
    for (let d = a; d <= b; d = add(d, 1)) delete ed.p.exceptions[d];
    drawEditor(true);
  }
  function touch() {
    ed.custom = true;
    let x = $('modelSelect');
    if (x) x.value = 'own';
  }
  function pickTemplate(v) {
    if (v === 'own') {
      touch();
      return;
    }
    ed.p.template = +v;
    ed.custom = false;
    ed.t = normalModel(s.templates[+v]);
    drawEditor(true);
  }
  function chooseKind(v) {
    if (ed.t.cycle === v) return;
    ed.t.cycle = v;
    touch();
    drawEditor(true);
  }
  function changeWeek(i) {
    let t = ed.t;
    if (t.days.includes(i)) t.days = t.days.filter((d) => d !== i);
    else t.days.push(i);
    t.days.sort();
    touch();
    drawEditor(true);
  }
  function setTime(i, key, v) {
    let t = ed.t;
    if (i === -1) t[key] = v;
    else {
      t.byDay[i] ??= { a: t.a, b: t.b };
      t.byDay[i][key] = v;
    }
    touch();
    if (t.cycle) preview();
    else if (t.uniform)
      ui.querySelectorAll('.weekday small').forEach((el, i) => {
        if (t.days.includes(i)) el.textContent = t.a + '–' + t.b;
      });
  }
  function timeBoxes(i = -1) {
    let t = ed.t,
      x = i === -1 ? t : t.byDay[i] || t;
    return (
      '<div class="row timeboxes">' +
      ['a', 'b']
        .map(
          (k, j) =>
            '<label>' +
            (j ? 'до' : 'с') +
            '<input type="time" aria-label="' +
            (i < 0 ? 'Смена' : weekdays[i]) +
            (j ? ' до' : ' с') +
            '" value="' +
            esc(x[k]) +
            '" data-change="times" data-index="' +
            i +
            '" data-time="' +
            k +
            '"></label>',
        )
        .join('') +
      '</div>'
    );
  }
  function scheduleForm() {
    let { t, p } = ed;
    let top = p
      ? '<section>' +
        line(
          'Активен в графике',
          p.fired ? 'Сотрудник уволен' : 'Показывать в календаре отдела',
          p.fired
            ? '—'
            : sw(
                p.calendar,
                () => {
                  ed.p.calendar = !ed.p.calendar;
                  drawEditor(true);
                },
                'Активен в графике',
              ),
        ) +
        field(
          'Шаблон сотрудника',
          '<select id="modelSelect" data-change="template">' +
            opts(
              {
                ...Object.fromEntries(s.templates.map((v, i) => [i, v.name + ' · ' + describe(v)])),
                own: 'Индивидуальный график',
              },
              ed.custom ? 'own' : p.template,
            ) +
            '</select>',
        ) +
        '<small>Изменения ниже относятся только к этому сотруднику. Общие шаблоны редактируются на вкладке «Шаблоны».</small></section>'
      : '<section>' +
        valField('Название шаблона', 't', 'name', t.name, 'text', 'maxlength="42"') +
        '<small>Изменения применятся ко всем, кто использует этот шаблон. Индивидуальные расписания и исключения сохранятся.</small></section>';
    let cards = ['Рабочая неделя', 'Сменный график']
      .map((l, i) =>
        B(
          '<span class="row">' +
            I(i ? 'reset' : 'calendar') +
            '<b>' +
            l +
            '</b></span><small>' +
            (i ? 'Цикл рабочих и выходных дней' : 'Настройка дней недели вручную') +
            '</small>',
          () => {
            chooseKind(!!i);
          },
          '',
          'modecard ' + (t.cycle === !!i ? 'chosen' : ''),
        ),
      )
      .join('');
    let weekForm =
      line(
        'Применить ко всем',
        'Общее время для рабочих дней',
        sw(
          t.uniform,
          () => {
            ed.t.uniform = !ed.t.uniform;
            ed.t.byDay = {};
            touch();
            drawEditor(true);
          },
          'Применить ко всем',
        ),
      ) +
      (t.uniform ? timeBoxes() : '') +
      weekdays
        .map(
          (d, i) =>
            '<div class="weekday"><div class="row">' +
            sw(
              t.days.includes(i),
              () => {
                changeWeek(i);
              },
              d,
            ) +
            d +
            '</div>' +
            (t.days.includes(i)
              ? t.uniform
                ? '<small>' + t.a + '–' + t.b + '</small>'
                : timeBoxes(i)
              : '<small>Выходной</small>') +
            '</div>',
        )
        .join('');
    let cycleForm =
      '<div class="cyclegrid">' +
      ['on', 'off', 'anchor']
        .map((k, i) =>
          field(
            ['Рабочих дней', 'Выходных дней', 'Дата старта цикла'][i],
            inp(
              k,
              t[k],
              i === 2 ? 'date' : 'number',
              'min="' +
                (i === 2 ? '2000-01-01' : '1') +
                '" ' +
                (i === 2 ? '' : 'max="31"') +
                ' data-change="cycle"',
            ),
          ),
        )
        .join('') +
      '</div>' +
      timeBoxes() +
      '<div id="cyclePreview">' +
      cyclePreview() +
      '</div>';
    return (
      top +
      '<section><h3>Рабочий шаблон</h3><div class="grid modecards">' +
      cards +
      '</div>' +
      (t.cycle ? cycleForm : weekForm) +
      '<p class="mut">Если окончание раньше начала, смена продолжается до следующего дня.</p></section>'
    );
  }
  function preview() {
    if ($('cyclePreview')) fill($('cyclePreview'), cyclePreview());
  }
  function previewMonth(k) {
    let d = new Date(ed.month);
    d.setUTCMonth(d.getUTCMonth() + k);
    ed.month = k ? iso(d) : s.date.slice(0, 8) + '01';
    preview();
  }
  function changeDay(d) {
    let p = ed.p;
    if (signs[p.exceptions[d]?.type]) return warn('Измените период на вкладке «Отсутствия»');
    if (p.exceptions[d]) delete p.exceptions[d];
    else
      p.exceptions[d] =
        modelShift(ed.t, d).type === 'work' ? { type: 'off' } : { type: 'work', a: ed.t.a, b: ed.t.b };
    preview();
  }
  function cyclePreview() {
    let { month, t, p } = ed,
      label = new Date(month).toLocaleDateString('ru', {
        month: 'long',
        year: 'numeric',
        timeZone: 'UTC',
      }),
      d = month,
      html =
        '<div class="between wrap"><div class="row">' +
        B(
          '',
          () => {
            previewMonth(-1);
          },
          'left',
          'mini',
          'Предыдущий месяц',
        ) +
        monthDropdown(label, month, true) +
        B(
          '',
          () => {
            previewMonth(1);
          },
          'right',
          'mini',
          'Следующий месяц',
        ) +
        '</div>' +
        B(
          'Сегодня',
          () => {
            previewMonth(0);
          },
          '',
          'mini',
        ) +
        '</div><div class="minical">' +
        days.map((d) => '<small>' + d + '</small>').join('') +
        '<span></span>'.repeat(dow(month));
    while (d.slice(0, 7) === month.slice(0, 7)) {
      const day = d;
      let x = p?.exceptions[d] || modelShift(t, d);
      let cl = 'mc ' + x.type + (p?.exceptions[d] ? ' manual' : '') + (d === s.date ? ' todaymark' : '');
      let text = signs[x.type] || Number(d.slice(8));
      html += p
        ? B(
            text,
            () => {
              changeDay(day);
            },
            '',
            cl,
            fmt(d) + ' · ' + types[x.type],
          )
        : '<span class="' + cl + '">' + text + '</span>';
      d = add(d, 1);
    }
    return (
      html +
      '</div><small>Бирюзовые дни — рабочие. ' +
      (p
        ? 'Нажмите на день для разового изменения. Повторный клик вернёт шаблон.'
        : 'Цикл повторяется от даты старта.') +
      '</small>'
    );
  }
  function warn(msg) {
    $('deskmsg').textContent = msg;
    $('deskmsg').className = 'danger';
    return false;
  }
  function commitEditor() {
    let { t, p, tid } = ed,
      bad = (x) => !x.a || !x.b || x.a === x.b;
    if (t.cycle && (!t.anchor || ![t.on, t.off].every((x) => Number.isInteger(x) && x > 0 && x <= 31)))
      return warn('Укажите старт цикла и от 1 до 31 дня каждого типа');
    if (!t.cycle && !t.days.length) return warn('Выберите хотя бы один рабочий день');
    if (bad(t) || Object.values(t.byDay).some(bad)) return warn('Проверьте время начала и окончания');
    if (!p) {
      if (!t.name.trim()) return warn('Укажите название шаблона');
      s.templates[tid < 0 ? s.templates.length : tid] = t;
    } else {
      if (ed.activate && (!p.calendar || p.fired))
        return warn('Для добавления включите сотрудника в графике');
      p.name = p.name.trim();
      if (ed.custom) p.personal = t;
      else delete p.personal;
      s.people[p.id] = p;
      if (ed.activate) {
        filter = 'all';
        search = '';
        archived = false;
        stateFilter = '';
        roleFilter = '';
        directoryQuery = '';
        folded = false;
      }
    }
    closeModal();
    if (p && ed.activate && tab === 2) tab = 1;
    update(
      p
        ? ed.activate
          ? p.name + ' добавлен в график'
          : 'Карточка сотрудника сохранена'
        : 'Шаблон сохранён',
    );
    if (p && ed.activate) {
      const row = ui.querySelector('[data-staff="' + p.id + '"]');
      if (row) row.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    }
  }
  function templates() {
    return (
      '<div class="panel directory"><div class="tools"><div><h2>Шаблоны графиков</h2><small>Общие режимы работы для всего отдела</small></div>' +
      B(
        'Создать шаблон',
        () => {
          editTemplate(-1);
        },
        'plus',
        'primary',
      ) +
      '</div>' +
      table(
        ['Название', 'Тип', 'Рабочие дни', 'Время', 'В графике', ''],
        s.templates.map((t, i) =>
          tr([
            '<b>' + esc(t.name) + '</b>',
            badge(t.cycle ? 'Сменный график' : 'Рабочая неделя', t.cycle ? 'violet' : 'blue'),
            t.cycle ? (t.on || 2) + ' через ' + (t.off || 2) : t.days.map((d) => days[d]).join(' · '),
            !t.cycle && t.uniform === false ? 'По дням' : t.a + '–' + t.b,
            staff().filter((p) => !p.personal && p.template === i).length,
            B(
              'Изменить',
              () => {
                editTemplate(i);
              },
              'edit',
              'plain link',
            ),
          ]),
        ),
      ) +
      '</div>' +
      tip(
        'Для назначения откройте сотрудника в календаре или на вкладке «Сотрудники» и выберите шаблон в его карточке.',
      )
    );
  }

  function line(title, sub, control) {
    return (
      '<div class="switchline"><div><h3>' +
      title +
      '</h3><small>' +
      sub +
      '</small></div>' +
      control +
      '</div>'
    );
  }

  function today() {
    let ps = group(),
      idx = next(),
      eligible = ps.filter((p) => !reason(p)).length;
    let rows = ps.map((p, i) => {
      let r = reason(p),
        limit = cap(p),
        n = count(p),
        v = p.period === 'day' ? n : count(p, p.period),
        total = p.period === 'day' ? limit : p.limit;
      return tr([
        '<div class="drag">' +
          (i + 1) +
          '<div style="display:grid">' +
          (i
            ? B(
                '',
                () => {
                  reorder(i, -1);
                },
                'up',
                'plain',
                'Поднять ' + p.name,
              )
            : '') +
          (i < ps.length - 1
            ? B(
                '',
                () => {
                  reorder(i, 1);
                },
                'down',
                'plain',
                'Опустить ' + p.name,
              )
            : '') +
          '</div></div>',
        B(
          person(p, i === idx ? 'Следующий в очереди' : cur().linked ? status(p) : 'Без учёта смен'),
          () => {
            limits(p.id);
          },
          '',
          'name plain',
        ),
        '<div class="row tight"><span><b>' + p.stage + '</b> / ' + p.max + '</span>' + '</div>',
        '<b>' +
          v +
          ' / ' +
          total +
          '</b> <small>' +
          periods[p.period].toLowerCase() +
          '</small><div class="meter"><i style="width:' +
          Math.min(100, (100 * v) / (total || 1)) +
          '%;background:' +
          (v >= total ? '#f59e0b' : '#3d9e97') +
          '"></i></div>',
        n + (cur().plans[s.date]?.[p.id] != null ? ' <small>/ ' + limit + ' по плану</small>' : ''),
        badge(r || 'Доступен', !r ? 'green' : r.startsWith('Лимит') ? 'amber' : 'gray'),
        sw(
          p.enabled,
          () => {
            toggleMember(p.id);
          },
          p.name,
        ),
        B(
          '',
          () => {
            limits(p.id);
          },
          'edit',
          'plain',
          'Лимиты · ' + p.name,
        ),
      ]);
    });
    let kpi = (label, value, hint) =>
      '<div class="panel kpi"><small>' +
      label +
      '</small><b>' +
      value +
      '</b><small>' +
      hint +
      '</small></div>';
    let sect = (name, body) => '<div class="panel pad"><h3>' + name + '</h3>' + body + '</div>';
    let def = (n, t) => '<div class="def"><span>' + n + '</span><strong>' + t + '</strong></div>';
    let overview = sect(
      'Правило группы',
      def('Воронка', esc(cur().pipeline) + ' → ' + esc(cur().stageName)) +
        def('Запуск', 'Вход сделки на этап') +
        def('Порядок', 'По кругу · ' + (cur().order === 'old' ? 'сначала старые' : 'сначала новые')) +
        def(
          'Рабочие часы',
          cur().hours ? esc(cur().a) + '–' + esc(cur().b) + ' ' + esc(s.timezone) : 'Без ограничений',
        ) +
        def('Сохранить ответственного', cur().keepCurrent ? 'Да' : 'Нет') +
        def('Участники', ps.length + ' в группе · участвуют ' + ps.filter((p) => p.enabled).length) +
        B(
          'Изменить правило',
          () => {
            go(4);
          },
          'settings',
          'link plain',
        ),
    );
    let avail = sect(
      'Доступность по графику',
      ps
        .map(
          (p) =>
            '<div class="between item">' +
            person(p, cur().linked ? status(p) : 'Без учёта смен') +
            badge(reason(p) || 'Доступен', reason(p) ? 'gray' : 'green') +
            '</div>',
        )
        .join(''),
    );
    return (
      '<div class="between wrap grouphead"><div class="row wrap"><h2>' +
      esc(cur().groupName) +
      '</h2>' +
      '</div><div class="seg">' +
      B(
        'Участники',
        () => {
          selectedFilter = 'all';
          render();
        },
        '',
        selectedFilter === 'all' ? 'chosen' : '',
      ) +
      B(
        'Обзор группы',
        () => {
          selectedFilter = 'summary';
          render();
        },
        '',
        selectedFilter === 'summary' ? 'chosen' : '',
      ) +
      '</div></div><div class="summary">' +
      kpi('Ожидают', cur().waiting, 'в очереди сейчас') +
      kpi('Распределены сегодня', assignedToday(cur()), 'подтверждённые назначения') +
      kpi(
        'Доступны сейчас',
        eligible + ' из ' + ps.length,
        cur().linked ? 'с учётом смен и лимитов' : 'без учёта смен',
      ) +
      kpi(
        'Сделок на этапе',
        ps.reduce((n, p) => n + p.stage, 0),
        cur().stageAsOf
          ? 'На ' + esc(new Date(cur().stageAsOf).toLocaleString('ru-RU', { timeZone: s.timezone }))
          : 'Снимок ещё не получен',
      ) +
      '</div>' +
      (selectedFilter === 'summary'
        ? '<div class="overview">' + overview + avail + '</div>'
        : '<div class="panel roster"><div class="tools"><div><h2>Участники распределения</h2><small>' +
          esc(cur().pipeline) +
          ' → ' +
          esc(cur().stageName) +
          '</small></div><div class="row wrap">' +
          B(
            cur().linked ? 'По графику' : 'Без графика',
            () => {
              go(4);
            },
            'calendar',
            'plain link',
          ) +
          B(
            'Добавить сотрудника',
            () => {
              openAmoPicker();
            },
            'userplus',
          ) +
          '</div></div>' +
          table(
            ['№', 'Сотрудник', 'На этапе', 'Лимит за период', 'Сегодня', 'Статус', 'Участие', ''],
            rows,
          ) +
          '</div>' +
          tip('Загрузка на этапе поступает из Core. Карандаш открывает настройки лимитов.'))
    );
  }

  function toggleMember(id) {
    let p = s.people[id];
    if (p.fired) return toast('Сотрудник уволен');
    let record = cur().members[id];
    record.enabled = !record.enabled;
    update(p.name + (record.enabled ? ' участвует' : ' отключён'));
  }
  function reorder(i, k) {
    let j = i + k;
    [cur().group[i], cur().group[j]] = [cur().group[j], cur().group[i]];
    update('Порядок изменён');
  }
  function limits(id) {
    let p = member(id);
    modal(
      'Лимиты сотрудника',
      person(p, availability(p)) +
        '<div class="grid">' +
        field('Максимум на этапе', num('max', p.max, 1)) +
        field('Лимит за период', num('limit', p.limit, 1)) +
        field('Период', sel('period', periods, p.period)) +
        '</div>' +
        tip(
          'Лимит этапа и лимит периода действуют одновременно. План на дату заменяет обычный дневной лимит.',
        ),
      (v) => {
        Object.assign(cur().members[id], {
          max: +v.max,
          limit: +v.limit,
          period: v.period,
        });
        return 'Лимиты обновлены';
      },
      'Сохранить',
      cur().group.length > 1
        ? B(
            'Убрать из группы',
            () => {
              removeMember(id);
            },
            '',
            'plain danger',
          )
        : '',
    );
  }
  function removeMember(id) {
    modal(
      'Убрать из распределения?',
      person(s.people[id]) + tip('График и история сотрудника сохранятся.'),
      () => {
        cur().group = cur().group.filter((i) => i !== id);
        cur().cursor %= cur().group.length;
        return 'Сотрудник убран';
      },
      'Убрать',
    );
  }
  function leadsDialog() {
    const o = cur();
    modal(
      'Симуляция распределения',
      field('Количество сделок', inp('qty', 5, 'number', 'min="1" max="100"')) +
        tip(
          'Прогноз для включённой группы и новых сделок без ответственного. Расчёт использует последний снимок данных и игнорирует паузу. Очередь, история и CRM останутся без изменений.',
        ) +
        (o.stageAsOf
          ? ''
          : '<p class="notice">Снимок этапа ещё не получен. Нагрузка на этапе принята за ноль.</p>') +
        '<div id="result" role="status"></div>',
      (v) => {
        const hits = {};
        let index = o.cursor;
        const rows = [];
        const people = group();
        for (let i = 0; i < +v.qty; i++) {
          let assigned = false;
          for (let step = 0; step < people.length; step++) {
            const p = people[index % people.length];
            index = (index + 1) % people.length;
            const n = hits[p.id] || 0;
            if (
              reason(p, true) ||
              p.stage + n >= p.max ||
              (cap(p) != null && count(p) + n >= cap(p)) ||
              (p.period !== 'day' && count(p, p.period) + n >= p.limit)
            )
              continue;
            hits[p.id] = n + 1;
            rows.push(tr([i + 1, esc(p.name)]));
            assigned = true;
            break;
          }
          if (!assigned) break;
        }
        fill(
          $('result'),
          '<p>Без получателя · ' + (+v.qty - rows.length) + '</p>' + table(['№', 'Получатель'], rows),
        );
        return false;
      },
      'Рассчитать',
    );
  }

  function queue() {
    const items = cur().queue;
    return (
      '<div class="panel"><div class="tools"><h2>Ожидают назначения · ' +
      cur().waiting +
      '</h2>' +
      B('Обновить очередь', refresh, 'reset') +
      '</div>' +
      (items.length
        ? table(
            ['Сделка', 'Поступила', 'Этап', 'Статус'],
            items.map((q) =>
              tr([
                '№' + esc(q.lead),
                short(q.date) + ' · ' + esc(q.time),
                esc(cur().stageName),
                badge(q.kind === 'confirming' ? 'Проверка назначения' : 'Ожидает', 'amber'),
              ]),
            ),
          )
        : '<div class="empty">Очередь пуста</div>') +
      '</div>' +
      tip(
        'Показано до 200 сделок. Порядок выдачи — ' +
          (cur().order === 'new' ? 'сначала новые.' : 'сначала старые.'),
      )
    );
  }

  let historyFilter = 'all';
  function historyPage() {
    const list = cur().history.filter((q) => historyFilter === 'all' || q.id == historyFilter);
    const labels = {
      assigned: 'Назначена',
      observed_target: 'Ответственный подтверждён без ответа на запись',
      kept: 'Ответственный сохранён',
      conflict: 'Конфликт',
      left: 'Вышла с этапа',
      rejected: 'Отказ',
      unconfirmed: 'Не подтверждена',
      shadow: 'Проверка без записи',
    };
    const users = Object.fromEntries(
      cur()
        .history.filter((q) => q.id)
        .map((q) => [q.id, s.people[q.id]?.name || 'ID ' + q.id]),
    );
    return (
      '<div class="panel"><div class="tools"><h2>История · ' +
      list.length +
      '</h2><select aria-label="Сотрудник" data-change="history"><option value="all">Все сотрудники</option>' +
      opts(users, historyFilter) +
      '</select></div>' +
      table(
        ['Дата и время', 'Сделка', 'Ответственный', 'Результат'],
        list.map((q) =>
          tr([
            short(q.date) + ' · ' + esc(q.time),
            '№' + esc(q.lead),
            q.id ? esc(users[q.id]) : '—',
            badge(labels[q.kind] || q.kind, q.kind === 'assigned' ? 'green' : 'gray'),
          ]),
        ),
      ) +
      (!list.length ? '<div class="empty">Событий пока нет</div>' : '') +
      '</div>' +
      tip('Показаны последние 200 событий группы.')
    );
  }
  function planning() {
    let ps = group(),
      values = cur().plans[plan] || {};
    return (
      '<form class="panel" data-save-plan><div class="tools"><div class="row wrap"><h2>План на дату</h2><input type="date" aria-label="Дата плана" min="' +
      s.date +
      '" value="' +
      plan +
      '" data-change="plan">' +
      badge(cur().plans[plan] ? 'Сохранён' : 'Черновик', cur().plans[plan] ? 'green' : 'gray') +
      '</div>' +
      B(
        'Копировать сегодня',
        () => {
          copyPlan();
        },
        'calendar',
      ) +
      '</div>' +
      table(
        ['Сотрудник', 'Лимит сегодня', 'План, сделок'],
        ps.map((p) => {
          return tr([
            person(p),
            cap(p) ?? 'По периоду',
            inp(
              'plan' + p.id,
              values[p.id] ?? (!p.enabled ? 0 : (cap(p) ?? 8)),
              'number',
              'min="0" max="999" data-plan data-input="plan" aria-label="' + esc(p.name) + '"',
            ),
          ]);
        }),
      ) +
      '<div class="tools"><div class="sum">Итого: <span id="sum"></span></div><div class="row">' +
      (cur().plans[plan]
        ? B(
            'Удалить план',
            () => {
              deletePlan();
            },
            '',
            'plain danger',
          )
        : '') +
      '<button class="primary">Сохранить план</button></div></div></form>' +
      tip(
        'План действует с полуночи по часовому поясу аккаунта. Лимиты этапа, недели и месяца сохраняются.',
      )
    );
  }
  function calcPlan() {
    $('sum').textContent =
      Array.from(ui.querySelectorAll('[data-plan]')).reduce((n, x) => n + (+x.value || 0), 0) +
      ' сделок';
  }
  function copyPlan() {
    for (let p of group()) ui.querySelector('[name="plan' + p.id + '"]').value = cap(p) ?? 8;
    calcPlan();
    toast('Значения скопированы в черновик');
  }
  function savePlan(e) {
    e.preventDefault();
    let f = new FormData(e.target);
    cur().plans[plan] = Object.fromEntries(group().map((p) => [p.id, +f.get('plan' + p.id)]));
    update('План сохранён на ' + fmt(plan));
  }
  function deletePlan() {
    modal(
      'Удалить план на ' + fmt(plan) + '?',
      '<p class="notice">Будут действовать обычные лимиты.</p>',
      () => {
        delete cur().plans[plan];
        return 'План удалён';
      },
      'Удалить',
    );
  }

  ui.addEventListener('input', (event) => {
    const el = event.target;
    const { value, name, dataset } = el;
    switch (dataset.input) {
      case 'groups':
        groupSearch = value;
        fill($('cards'), groupCards());
        break;
      case 'member':
        findMember = value;
        fillChoices();
        break;
      case 'limit':
        editGroup.members[dataset.member][name] = +value;
        break;
      case 'calendar':
        setSearch(value);
        break;
      case 'employees':
        directoryQuery = value;
        refreshDirectory();
        break;
      case 'editor':
        ed[dataset.object][name] = value;
        break;
      case 'plan':
        calcPlan();
        break;
    }
  });
  ui.addEventListener('change', (event) => {
    const el = event.target;
    const { value, name, dataset } = el;
    switch (dataset.change) {
      case 'pipeline':
        refreshStages();
        break;
      case 'manager':
        if (value && editGroup.managerIds.length < 50) {
          editGroup.managerIds.push(+value);
          fillManagers();
        }
        break;
      case 'stageName':
      case 'groupActive':
        if (groupCatalog) routeFeedback();
        break;
      case 'group':
        openGroup(+value, tab);
        break;
      case 'groups':
        groupFilter = value;
        fill($('cards'), groupCards());
        break;
      case 'hours':
        $('ghours').hidden = !el.checked;
        break;
      case 'shifts':
        editGroup.linked = el.checked;
        fillMembers();
        break;
      case 'period':
        editGroup.members[dataset.member].period = value;
        break;
      case 'role':
        roleFilter = value;
        refreshDirectory();
        break;
      case 'status':
        stateFilter = value;
        refreshDirectory();
        break;
      case 'times':
        setTime(+dataset.index, dataset.time, value);
        break;
      case 'template':
        pickTemplate(value);
        break;
      case 'cycle':
        ed.t[name] = name === 'anchor' ? value : +value;
        touch();
        preview();
        break;
      case 'history':
        historyFilter = value;
        render();
        break;
      case 'plan':
        if (value >= s.date) {
          plan = value;
          render();
        } else el.value = plan;
        break;
      case 'view':
        view = s.preferences.view = value;
        update('Вид календаря сохранён');
        break;
      case 'order':
        s.preferences.order = value;
        update('Порядок для новых групп сохранён');
        break;
    }
  });
  ui.addEventListener('submit', (event) => {
    if (event.target.hasAttribute('data-save-plan')) savePlan(event);
  });
  for (const type of ['keydown', 'keypress', 'keyup'])
    ui.addEventListener(type, (e) => e.stopPropagation());
  applySnapshot(initial);
  render();
  return function dispose() {
    lifetime.abort();
    clearTimeout(toastTimer);
    if ($('modal').open) $('modal').close();
    host.remove();
  };
}
