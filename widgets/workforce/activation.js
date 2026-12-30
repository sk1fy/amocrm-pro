// Keep phone parsing in sync with platformlifecycle.ContactPhone.
function contactPhone(value) {
  const raw = value.trim();
  if (new TextEncoder().encode(raw).length > 48 || !/^\+?[0-9\s().-]+$/.test(raw)) return '';
  let digits = raw.replace(/\D/g, '');
  if (!raw.startsWith('+') && /^8\d{10}$/.test(digits)) digits = '7' + digits.slice(1);
  return /^[1-9]\d{7,14}$/.test(digits) ? '+' + digits : '';
}

async function activateInstallation(host, request, signal) {
  const state = await request();
  if (state?.activated === true) return;
  if (signal.aborted || !host.isConnected) throw Error('aborted');
  if (
    state?.activated !== false ||
    typeof state.episode !== 'string' ||
    !state.episode.trim() ||
    typeof state.profile?.name !== 'string' ||
    !state.profile.name.trim()
  )
    throw Object.assign(Error('profile'), { code: 'activation_profile_unavailable' });

  // Use the same flow on first load and when an existing workspace needs a new activation.
  const parent = host.shadowRoot || host;
  const view = parent.querySelector('.viewport');
  if (view) view.style.display = 'none';
  else host.replaceChildren();
  const card = document.createElement('div');
  const panel = card.attachShadow({ mode: 'open' });
  const style = document.createElement('style');
  style.textContent = css;
  const form = document.createElement('form');
  form.className = 'panel activation';
  form.autocomplete = 'off';
  form.innerHTML = `
    <div><small>Ракурс · Активация виджета</small><h2></h2></div>
    <p>Для связи по вопросам работы виджета Ракурс получит ваш телефон и данные профиля amoCRM.</p>
    <p class="notice"></p>
    <label class="field">Телефон для связи
      <input type="tel" required maxlength="48" autocomplete="off" placeholder="+7 (___) ___-__-__">
    </label>
    <label class="activation-consent"><input type="checkbox" required autocomplete="off">
      Разрешаю связаться со мной по вопросам работы этого виджета.
    </label>
    <button type="submit" class="primary" disabled>Активировать</button>
    <p role="status" aria-live="polite"></p>
  `;
  form.querySelector('h2').textContent = title;
  const { name, role, email } = state.profile;
  form.querySelector('.notice').textContent = [name, role, email].filter(Boolean).join(' · ');
  const phone = form.querySelector('[type=tel]');
  const consent = form.querySelector('[type=checkbox]');
  const submit = form.querySelector('button');
  const status = form.querySelector('[role=status]');
  panel.append(style, form);
  parent.append(card);
  let saving = false;
  function validate() {
    const valid = contactPhone(phone.value);
    status.textContent = !valid && phone.value ? 'Укажите номер с кодом страны, от 8 до 15 цифр.' : '';
    submit.disabled = saving || !valid || !consent.checked;
  }
  form.oninput = validate;
  form.onkeydown = (event) => event.stopPropagation();
  let abort;
  try {
    await new Promise((resolve, reject) => {
      abort = () => reject(Error('aborted'));
      signal.addEventListener('abort', abort, { once: true });
      form.onsubmit = async (event) => {
        event.preventDefault();
        event.stopPropagation();
        const number = contactPhone(phone.value);
        if (saving || !consent.checked || !number || signal.aborted || !card.isConnected) return;
        saving = true;
        submit.disabled = consent.disabled = phone.disabled = true;
        status.textContent = 'Подтверждаем активацию…';
        try {
          const result = await request({
            episode: state.episode,
            phone: number,
            consent_version: 'contact-v1',
          });
          if (result?.activated !== true || result.episode !== state.episode)
            throw Object.assign(Error('activation'), { code: 'activation_changed' });
          resolve();
        } catch (error) {
          if (error.status === 400 && error.code === 'invalid_activation_contact') {
            saving = false;
            consent.checked = false;
            consent.disabled = phone.disabled = false;
            status.textContent = 'Проверьте номер телефона и подтвердите согласие.';
            return;
          }
          reject(error);
        }
      };
    });
  } finally {
    signal.removeEventListener('abort', abort);
    phone.value = '';
    consent.checked = false;
    card.remove();
    if (view) view.style.removeProperty('display');
  }
}
