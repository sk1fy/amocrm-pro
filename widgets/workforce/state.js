// CRM IDs are stable across both integrations. Never serialize browser indexes or dashboard data.
function screenState(data) {
  const config = structuredClone(data.config);
  const groups = config.groups || [];
  const people = {};
  for (const p of config.people || []) {
    people[p.amoUserId] = { ...p, id: p.amoUserId, exceptions: p.exceptions || {} };
  }
  for (const o of groups) {
    const board = data.dashboard?.[o.id] || {};
    o.plans ||= {};
    o.cursor = board.cursor || 0;
    o.waiting = board.waiting || 0;
    o.history = board.history || [];
    o.queue = board.queue || [];
    o.stats = board.stats || {};
    o.stageAsOf = board.stageAsOf;
    for (const id of o.group) {
      const m = o.members[id];
      people[id] = { id, amoUserId: id, name: m.name };
      m.stage = o.stats[id]?.stage || 0;
    }
  }
  return {
    date: data.date,
    time: data.time,
    timezone: data.timezone,
    people,
    templates: config.templates || [],
    groups,
    nextGroup: Math.max(0, ...groups.map((o) => o.id)) + 1,
    preferences: { view: 'month', compact: false, order: 'old', linked: false, ...config.preferences },
    installed: kind === 'schedule' ? !!config.installed : !!data.schedule_available,
    availability: data.availability || {},
  };
}

function configuration(s) {
  if (kind === 'schedule') {
    const { view, compact } = s.preferences;
    const people = Object.values(s.people).map(
      ({ amoUserId, name, role, position, phone, calendar, fired, template, personal, exceptions }) => ({
        amoUserId,
        name,
        role,
        position,
        phone,
        calendar,
        fired,
        template,
        personal,
        exceptions,
      }),
    );
    return { people, templates: s.templates, preferences: { view, compact }, installed: s.installed };
  }
  const { order, linked } = s.preferences;
  const groups = s.groups.map((o) => {
    const {
      id,
      groupName,
      pipelineId,
      stageId,
      pipeline,
      stageName,
      group,
      active,
      linked,
      keepCurrent,
      hours,
      a,
      b,
      days,
      order,
    } = o;
    const members = Object.fromEntries(
      group.map((id) => {
        const { enabled, max, limit, period } = o.members[id];
        return [id, { name: s.people[id].name, enabled, max, limit, period }];
      }),
    );
    const plans = Object.fromEntries(
      Object.entries(o.plans).map(([date, values]) => [
        date,
        Object.fromEntries(Object.entries(values).filter(([id]) => Object.hasOwn(members, id))),
      ]),
    );
    return {
      id,
      groupName,
      pipelineId,
      stageId,
      pipeline,
      stageName,
      group,
      members,
      active,
      linked,
      managerIds: o.managerIds || [],
      keepCurrent: !!keepCurrent,
      hours,
      a,
      b,
      days,
      order,
      plans,
    };
  });
  return { groups, preferences: { order, linked } };
}
