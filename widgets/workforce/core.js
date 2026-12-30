// Each call lets amoCRM obtain a fresh disposable token. Never cache the SDK request.
function createCore(widget, lifetime, onActivationRequired) {
  const base = coreOrigin + '/api/v1/widget/workforce/' + kind + '/';
  const activation = coreOrigin + '/api/v1/widget/activation';
  function request(path, signal = lifetime, body) {
    return new Promise((resolve, reject) => {
      if (signal.aborted || lifetime.aborted) return reject(Error('aborted'));
      if (typeof widget.$authorizedAjax !== 'function')
        return reject(Object.assign(Error('sdk'), { status: 401 }));
      let xhr,
        done = false;
      function finish(callback, value) {
        if (done) return;
        done = true;
        clearTimeout(timer);
        signal.removeEventListener('abort', cancel);
        lifetime.removeEventListener('abort', cancel);
        callback(value);
      }
      function cancel() {
        finish(reject, Error('aborted'));
        xhr?.abort?.();
      }
      const timer = setTimeout(cancel, 25000);
      signal.addEventListener('abort', cancel, { once: true });
      lifetime.addEventListener('abort', cancel, { once: true });
      try {
        const method = body ? 'POST' : 'GET';
        const options = {
          url: path === 'activation' ? activation : base + path,
          type: method,
          method,
          dataType: 'json',
          timeout: 20000,
        };
        if (body)
          Object.assign(options, {
            contentType: 'application/json',
            data: JSON.stringify(body),
            processData: false,
            headers: path === 'activation' ? {} : { 'Idempotency-Key': crypto.randomUUID() },
          });
        xhr = widget.$authorizedAjax(options);
        xhr.done((data) => finish(resolve, data));
        xhr.fail((response) =>
          finish(
            reject,
            Object.assign(Error('core'), {
              status: response?.status || 0,
              code: response?.responseJSON?.error?.code,
            }),
          ),
        );
      } catch (error) {
        finish(reject, error);
      }
    });
  }
  return {
    bootstrap: async () => {
      let result;
      try {
        result = await request('bootstrap');
      } catch (error) {
        if (error.status !== 403 || error.code !== 'activation_required') throw error;
        await onActivationRequired((body) => request('activation', lifetime, body));
        // One fresh request, including when the GET already confirmed activation.
        result = await request('bootstrap');
      }
      if (!Number.isSafeInteger(result?.version) || !result.config || !result.date || !result.time)
        throw Error('format');
      if (result.is_admin !== true && !(kind === 'distribution' && result.can_manage === true))
        throw Object.assign(Error('admin'), { status: 403 });
      return result;
    },
    users: async (signal) => (await request('users', signal)).users || [],
    references: (signal) => request('references', signal),
    save: (path, version, config) => request(path, lifetime, { version, config }),
  };
}

function coreMessage(error) {
  if (error.code === 'activation_changed')
    return 'Установка виджета изменилась. Повторите проверку подключения и подтвердите контакт заново.';
  if (
    error.code === 'activation_required' ||
    error.code === 'activation_unavailable' ||
    error.code === 'activation_profile_unavailable'
  )
    return 'Не удалось подтвердить активацию. Проверьте подключение виджета и повторите проверку.';

  return (
    {
      400: 'Проверьте данные формы и повторите операцию.',
      401: 'Не удалось подтвердить вход. Обновите страницу и проверьте авторизацию интеграции в Core.',
      403: 'Недостаточно прав. Обратитесь к администратору amoCRM.',
      409: 'Данные уже изменились. Обновите страницу виджета и проверьте изменения перед повтором.',
      422: 'Проверьте данные формы, сотрудников и настройки группы.',
      429: 'Слишком много запросов. Повторите попытку через минуту.',
    }[error.status] || 'Не удалось получить ответ Core. Проверьте подключение и настройки интеграции.'
  );
}
