const $ = selector => document.querySelector(selector);
const weekdays = {
  monday: 'Понедельник', tuesday: 'Вторник', wednesday: 'Среда', thursday: 'Четверг',
  friday: 'Пятница', saturday: 'Суббота', sunday: 'Воскресенье'
};
const phases = {comparing: 'Сравнение файлов', checking: 'Проверка', copying: 'Копирование', publishing: 'Публикация', rotating: 'Ротация'};
const outcomes = {
  running: 'Выполняется', success: 'Успешно', failed: 'Ошибка',
  skipped: 'Пропущено', interrupted: 'Прервано'
};
const reasons = new Map(Object.entries({
  restart: 'перезапуск службы', recovery_failed: 'ошибка восстановления',
  operator_skip: 'пропущено администратором', rotation_pending: 'ожидается подтверждение ротации',
  already_running: 'задание уже выполняется', source_empty: 'каталог источника пуст',
  schedule_missed: 'время запуска пропущено', source_unreachable: 'источник недоступен',
  disk_missing: 'диск отсутствует', disk_unmounted: 'диск не смонтирован',
  uuid_mismatch: 'UUID диска изменился', pbs_conflict: 'пересечение с хранилищем PBS',
  smb_source_unavailable: 'не удалось открыть источник SMB',
  rsync_11: 'ошибка записи или чтения файла, проверьте место на диске',
  mirror_failed: 'ошибка зеркала', generation_failed: 'не удалось создать поколение',
  rotation_changed: 'изменился состав поколений', cancelled: 'операция прервана',
  insufficient_space: 'недостаточно свободного места', rsync_23: 'часть файлов не передана',
  rsync_24: 'при копировании исчезли файлы', rsync_30: 'истекло время ожидания данных',
  rsync_255: 'ошибка подключения SSH',
  generation_layout: 'нарушена структура поколений',
  target_missing: 'каталог назначения отсутствует'
}));
const utc = new Intl.DateTimeFormat('ru-RU', {
  timeZone: 'UTC', day: '2-digit', month: '2-digit', year: 'numeric', hour: '2-digit', minute: '2-digit'
});
const date = value => value ? utc.format(new Date(value)).replace(',', '') : '—';
const failed = run => run.result === 'failed' || run.result === 'interrupted';

function add(parent, tag, text, style = '') {
  const node = document.createElement(tag);
  node.textContent = text;
  node.className = style;
  parent.append(node);
  return node;
}

function result(run) {
  const reason = reasons.get(run.reason) || run.reason;
  return outcomes[run.result] + (reason ? ' — ' + reason : '');
}

function openDetails(job, title) {
  $('#detail-title').textContent = title + ' · ' + job.name + ' (#' + job.id + ')';
  const content = $('#detail');
  content.replaceChildren();
  $('dialog').showModal();
  return content;
}

function historyDialog(job) {
  const content = openDetails(job, 'История запусков · UTC');
  const runs = job.status.history;
  if (!runs.length) return add(content, 'div', 'Запусков пока нет');
  const table = add(content, 'table', '');
  const header = table.createTHead().insertRow();
  for (const label of ['По расписанию', 'Фактический старт', 'Завершение', 'Результат']) {
    add(header, 'th', label);
  }
  const body = table.createTBody();
  for (const run of runs) {
    const row = body.insertRow();
    row.insertCell().textContent = run.trigger === 'manual' ? 'Вручную' : date(run.scheduled_at);
    row.insertCell().textContent = date(run.started_at);
    row.insertCell().textContent = date(run.finished_at);
    add(row.insertCell(), 'span', result(run), failed(run) ? 'error' : '');
  }
}

function errorDialog(job) {
  const content = openDetails(job, job.blocked ? 'Блокировка' : 'Ошибки');
  const errors = job.status.history.filter(failed);
  if (!errors.length) add(content, 'div', 'Причина блокировки не сохранилась в истории.');
  for (const run of errors) {
    add(content, 'div', date(run.finished_at) + ' UTC · ' + result(run), 'error');
    add(content, 'small', 'Код ошибки · ' + run.reason);
  }
  if (job.blocked) {
    const advice = !job.status.recovery && errors[0]?.reason === 'pbs_conflict'
      ? 'Проверьте пересечение с хранилищем PBS. Выберите другой каталог в редакторе или устраните конфликт и повторно проверьте привязку диска.'
      : 'Проверьте журнал службы, доступность источника и диск назначения перед разблокировкой.';
    add(content, 'div', advice, 'advice');
    add(content, 'small', job.destination.path + ' · UUID ' + job.destination.uuid);
  }
}

function renderJob(body, job) {
  const row = body.insertRow();
  const scheduled = job.mode === 'scheduled';
  const name = row.insertCell();
  add(name, 'strong', job.name);
  add(name, 'small', '#' + job.id + ' · ' + (scheduled ? 'По расписанию' : 'Ручное'));
  const src = job.source;
  const source = row.insertCell();
  const account = src.ssh || src.smb;
  const port = src.ssh ? ':' + (src.ssh.port || 22) : '';
  add(source, 'span', account.login + '@' + src.host + port);
  const path = src.smb ? '//' + src.smb.share + (src.path ? '/' + src.path : '') : src.path;
  add(source, 'small', src.protocol.toUpperCase() + ' · ' + path);
  const target = row.insertCell();
  target.textContent = job.destination.path;
  target.title = 'UUID ' + job.destination.uuid;
  const schedule = row.insertCell();
  if (scheduled) {
    const s = job.schedule;
    add(schedule, 'span', (s.type === 'daily' ? 'Ежедневно' : weekdays[s.weekday]) + ' · ' + s.time_utc);
    if (!s.enabled) add(schedule, 'small', 'Выключено', 'warn');
    add(schedule, 'button', 'Подробно', 'link').onclick = () => historyDialog(job);
  } else schedule.textContent = '—';

  const state = row.insertCell();
  const {phase, history, last_success} = job.status;
  if (!phase && !job.status.recovery) add(target, 'button', 'Привязка диска', 'link').onclick = () => bindingDialog(job);
  const latest = history[0];
  if (phase) add(state, 'strong', phases[phase], 'ok');
  if (job.blocked) {
    add(state, 'strong', 'Заблокировано', 'error');
    const cause = history.find(failed);
    add(state, 'small', cause ? result(cause) : 'Требуется проверка');
  } else if (!phase) {
    add(state, 'span', latest ? result(latest) : 'Нет запусков',
      latest && failed(latest) ? 'error' : latest?.result === 'skipped' ? 'warn' : '');
  }
  if (job.blocked || history.some(failed)) {
    add(state, 'button', job.blocked ? 'Что делать?' : 'Ошибки', 'link').onclick = () => errorDialog(job);
  }
  row.insertCell().textContent = date(last_success);
  row.insertCell().append($('#actions').content.cloneNode(true));
  row.querySelector('.size').onclick = () => sizeDialog(job);
  const play = row.querySelector('.play');
  play.disabled = !!phase || job.blocked;
  play.onclick = () => playDialog(job);
  const compare = row.querySelector('.compare');
  compare.disabled = !!phase || job.blocked;
  compare.onclick = () => compareDialog(job);
  row.querySelector('.size').disabled = phase === 'comparing';
  const edit = row.querySelector('.edit');
  if (job.status.recovery) add(state, 'button', 'Восстановление', 'link').onclick = () => recoveryDialog(job);
  edit.disabled = !!phase || !!job.status.recovery;
  edit.onclick = () => openEditor(job.id);
}

let refreshTimer, lastJobs, refreshSequence = 0;
async function loadJobs() {
  clearTimeout(refreshTimer);
  const sequence = ++refreshSequence;
  const status = $('[role=status]');
  const activity = $('#activity');
  const body = $('#jobs tbody');
  $('#refresh').disabled = true;
  try {
    const response = await fetch('/api/jobs');
    if (!response.ok) throw new Error();
    const jobs = await response.json();
    if (sequence !== refreshSequence) return;
    const snapshot = JSON.stringify(jobs);
    if (lastJobs !== snapshot) {
      body.replaceChildren();
      for (const job of jobs) renderJob(body, job);
      lastJobs = snapshot;
    }
    const count = jobs.filter(job => job.status.phase && job.status.phase !== 'comparing').length;
    if (jobs.some(job => job.status.phase)) refreshTimer = setTimeout(loadJobs, 3000);
    else if (jobs.some(job => job.schedule?.enabled && !job.blocked)) {
      // Refresh just after a UTC minute boundary to pick up starts from the service.
      refreshTimer = setTimeout(loadJobs, 60000 - Date.now() % 60000 + 1500);
    }
    activity.textContent = count ? 'Running jobs: ' + count : 'Idle';
    activity.classList.toggle('running', count > 0);
    status.textContent = jobs.length ? '' : 'Заданий нет';
    status.hidden = jobs.length > 0;
  } catch {
    if (sequence !== refreshSequence) return;
    body.replaceChildren();
    lastJobs = undefined;
    activity.textContent = '—';
    status.hidden = false;
    status.textContent = 'Не удалось загрузить задания. Обновите список.';
  } finally {
    if (sequence === refreshSequence) $('#refresh').disabled = false;
  }
}
$('#refresh').onclick = loadJobs;
loadJobs();

function sizeDialog(job) {
  const box = openDetails(job, 'Размер источника');
  const src = job.source;
  const location = src.ssh ? sourcePath(src) : sourcePath(src).slice(2);
  add(box, 'strong', src.protocol.toUpperCase() + ' · ' + (src.ssh || src.smb).login + '@' + location);
  add(box, 'div', 'Обход всех вложенных папок может создать нагрузку на сервер и сеть. Закрытие окна отменит запрос.', 'advice');
  const output = add(box, 'div', '', 'totals');
  const button = add(box, 'button', 'Рассчитать', 'primary');
  const controller = new AbortController();
  $('dialog').addEventListener('close', () => controller.abort(), {once:true});
  button.onclick = async () => {
    button.disabled = true;
    output.className = 'totals';
    output.textContent = 'Считаем файлы и папки…';
    try {
      const response = await fetch('/api/jobs/' + job.id + '/size?confirmed=true', {
        method:'POST', signal:controller.signal
      });
      if (!response.ok) throw new Error(await response.text());
      const data = await response.json();
      const bytes = BigInt(data.bytes);
      const units = ['Б','КиБ','МиБ','ГиБ','ТиБ','ПиБ','ЭиБ'];
      let size = Number(bytes), i = 0;
      while (size >= 1024 && i < units.length - 1) { size /= 1024; i++; }
      output.replaceChildren();
      for (const [label,value] of [
        ['Объём',size.toLocaleString('ru',{maximumFractionDigits:2}) + ' ' + units[i]],
        ['Файлы',BigInt(data.files).toLocaleString('ru')],
        ['Папки',BigInt(data.directories).toLocaleString('ru')]
      ]) {
        const part = add(output, 'div', '');
        add(part, 'small', label);
        add(part, 'strong', value);
      }
      add(output, 'small', bytes.toLocaleString('ru') + ' байт · Логический размер обычных файлов, без перехода по ссылкам.');
    } catch (err) {
      output.className = 'totals error';
      output.textContent = err.message;
    } finally {
      button.disabled = false;
      button.textContent = 'Повторить';
    }
  };
}

$('#journal').onclick = async () => {
  const content = $('#detail');
  $('#detail-title').textContent = 'Журнал · UTC';
  const box = document.createElement('div');
  content.replaceChildren(box);
  $('dialog').showModal();
  box.textContent = 'Читаем журнал…';
  try {
    const response = await fetch('/api/log');
    if (!response.ok) throw new Error(await response.text());
    const entries = await response.json();
    box.textContent = entries.length ? 'Последние записи · до 100' : 'Журнал пуст';
    for (const e of entries) {
      const item = add(box, 'div', '', 'log-item');
      add(item, 'small', e.at.slice(0,19).replace('T',' ') + ' · ' + e.stage +
        (e.job ? ' · #' + e.job : '') + (e.attempt ? ' · ' + e.attempt : ''));
      add(item, 'div', e.message);
    }
  } catch (err) { box.textContent = err.message; }
};

async function recoveryDialog(job) {
  const box = add(openDetails(job, 'Восстановление'), 'div', 'Проверяем состояние…');
  const url = '/api/jobs/' + job.id + '/recovery';
  try {
    const response = await fetch(url);
    if (!response.ok) throw new Error(await response.text());
    const plan = await response.json();
    if (!box.isConnected) return;
    box.textContent = job.source.host + ' → ' + job.destination.path;
    add(box, 'small', 'UUID ' + job.destination.uuid + ' · Попытка ' + plan.attempt);
    add(box, 'p', 'Сначала проверьте причину сбоя, источник и диск назначения.', 'warn');
    function choice(action, title, warning) {
      add(box, 'p', warning);
      add(box, 'button', title).onclick = async event => {
        event.preventDefault();
        if (!confirm(job.name + ' · ' + job.destination.path + '\n' + warning + '\n' + title + '?')) return;
        box.textContent = 'Выполняется… Закрытие окна не остановит операцию.';
        try {
          const reply = await fetch(url, {method: 'POST', headers: {'Content-Type':'application/json'},
            body: JSON.stringify({plan, action, confirmed: true})});
          const message = await reply.text();
          box.textContent = message;
          notice(message, !reply.ok);
        } catch {
          box.textContent = 'Связь потеряна. Проверьте состояние задания перед повтором.';
        }
        await loadJobs();
      };
    }
    const mirror = plan.kind === 'mirror';
    if (mirror || plan.kind === 'unfinished') {
      choice('resume', 'Продолжить синхронизацию', mirror
        ? 'Зеркало заново обойдёт источник и удалит лишние файлы назначения после успешной передачи.'
        : 'Новый обход текущего источника. Лишние файлы будут удалены только из незавершённой копии. Ротация потребует отдельного подтверждения.');
    }
    if (plan.kind === 'rotate') {
      choice('rotate', 'Удалить ' + plan.oldest, 'Поколение ' + plan.target + ' опубликовано. Будет безвозвратно удалено старейшее поколение ' + plan.oldest + '.');
    } else if (plan.kind === 'finalize') {
      choice('finalize', 'Завершить публикацию', 'Подтвердить состояние поколения ' + plan.target + ' без удаления каталогов.');
    } else {
      choice('skip', 'Пропустить резервирование', mirror
        ? 'Уже записанные файлы зеркала останутся на месте.'
        : plan.target ? 'Удалить только ' + plan.target + '.incomplete, если он существует. Опубликованные поколения сохранятся.' : 'Пропустить попытку без удаления поколений.');
    }
  } catch (error) {
    box.textContent = error.message;
  }
}

async function bindingDialog(job) {
  const box = add(openDetails(job, 'Привязка диска'), 'div', 'Проверяем диск и каталог…');
  const url = '/api/jobs/' + job.id + '/binding';
  try {
    const response = await fetch(url);
    if (!response.ok) throw new Error(await response.text());
    const plan = await response.json();
    if (!box.isConnected) return;
    if (plan.path !== job.destination.path || plan.old_uuid !== job.destination.uuid || plan.mode !== job.mode) {
      throw new Error('Задание изменилось. Обновите список.');
    }
    const mirror = plan.mode === 'manual';
    const same = plan.old_uuid === plan.new_uuid;
    box.textContent = plan.path;
    add(box, 'p', 'Сохранённый UUID · ' + plan.old_uuid);
    add(box, 'p', 'На диске · ' + plan.new_uuid);
    if (!mirror) {
      const dates = plan.disk.generations.map(name => name.replace(/^(....-..-..)_(..)(..)(?:_(.+))?$/, (_, day, h, m, n) => day + ' ' + h + ':' + m + ' UTC' + (n ? ' №' + n : '')));
      add(box, 'p', dates.length ? 'Поколения · ' + dates.join(' → ') : 'Пустой каталог. Поколений пока нет.');
    }
    const warning = mirror
      ? 'При следующем запуске зеркало удалит из назначения файлы, которых нет в источнике.'
      : 'Проверьте перенесённые папки. При следующей ротации старейшее поколение может быть удалено.';
    add(box, 'p', warning, 'warn');
    add(box, 'p', 'Изменится только это задание. Копирование не запустится. Включённое расписание продолжит работу.');
    const title = same ? 'Подтвердить возврат диска' : mirror ? 'Привязать диск' : 'Использовать текущие папки';
    add(box, 'button', title).onclick = async event => {
      event.preventDefault();
      if (!confirm(title + '?\n' + plan.path + '\n' + plan.old_uuid + ' → ' + plan.new_uuid + '\n' + warning)) return;
      box.textContent = 'Повторно проверяем привязку…';
      try {
        const reply = await fetch(url, {method: 'POST', headers: {'Content-Type': 'application/json'},
          body: JSON.stringify({plan, confirmed: true})});
        box.textContent = reply.ok ? 'Привязка подтверждена. Копирование не запускалось.' : await reply.text();
      } catch {
        box.textContent = 'Связь потеряна. Проверьте привязку перед повтором.';
      }
      await loadJobs();
    };
  } catch (error) {
    box.textContent = error.message;
  }
}

function compareDialog(job) {
  const box = openDetails(job, 'Сравнение по контрольным суммам');
  const scheduled = job.mode === 'scheduled';
  add(box, 'strong', sourcePath(job.source) + ' → ' + job.destination.path);
  add(box, 'p', scheduled ? 'Проверяем последнее опубликованное поколение.' : 'Проверяем файлы ручного зеркала.');
  add(box, 'p', 'Чтение содержимого файлов может занять несколько часов и нагрузить сервер, диски и сеть. До завершения проверки это задание нельзя запустить. Закрытие окна отменит проверку.', 'advice');
  add(box, 'small', 'Сравниваем обычные файлы по содержимому. Время изменения, права и ссылки не учитываются. Файлы останутся без изменений.');
  const output = add(box, 'div', '', 'comparison');
  const start = add(box, 'button', 'Сравнить файлы', 'primary');
  const controller = new AbortController();
  $('dialog').addEventListener('close', () => controller.abort(), {once: true});
  start.onclick = async () => {
    start.disabled = true;
    output.textContent = 'Читаем файлы и сверяем контрольные суммы…';
    try {
      const response = await fetch('/api/jobs/' + job.id + '/compare?confirmed=true', {
        method: 'POST', signal: controller.signal
      });
      if (!response.ok) throw new Error(await response.text());
      const data = await response.json();
      output.replaceChildren();
      if (data.generation) add(output, 'strong', 'Поколение · ' + data.generation);
      const differences = data.changed.count + data.source_only.count + data.backup_only.count;
      const title = differences ? 'Расхождений · ' + differences.toLocaleString('ru') :
        data.equal.count ? 'Содержимое всех файлов совпадает' : 'С обеих сторон нет обычных файлов';
      add(output, 'p', title, differences ? 'warn' : 'ok');
      for (const [label, group] of [
        ['Содержимое различается', data.changed], ['Только в источнике', data.source_only],
        ['Только в копии', data.backup_only], ['Совпадают', data.equal]
      ]) {
        const text = label + ' · ' + group.count.toLocaleString('ru');
        if (!group.count) { add(output, 'small', text); continue; }
        const details = add(output, 'details', '');
        add(details, 'summary', text);
        if (group.names.length < group.count) add(details, 'small', 'Показано имён · ' + group.names.length);
        const names = add(details, 'ul', '');
        for (const name of group.names) add(names, 'li', name);
      }
      start.textContent = 'Сравнить ещё раз';
    } catch (error) {
      if (!controller.signal.aborted) {
        output.replaceChildren();
        add(output, 'p', error.message, 'error');
      }
    } finally {
      start.disabled = false;
    }
  };
}

async function playDialog(job) {
  const box = add(openDetails(job, 'Запуск'), 'div', 'Проверяем условия запуска…', 'play-plan');
  const url = '/api/jobs/' + job.id + '/play';
  const dialog = $('dialog');
  try {
    const response = await fetch(url, {cache: 'no-store'});
    if (!response.ok) throw new Error(await response.text());
    const plan = await response.json();
    if (!box.isConnected || !dialog.open) return;
    if (plan.name !== job.name || plan.mode !== job.mode || plan.path !== job.destination.path ||
        plan.uuid !== job.destination.uuid || JSON.stringify(plan.source) !== JSON.stringify(job.source)) {
      throw new Error('Задание изменилось. Обновите список перед запуском.');
    }
    const mirror = plan.mode === 'manual';
    box.textContent = '';
    add(box, 'small', 'Источник');
    add(box, 'strong', sourcePath(plan.source));
    add(box, 'small', 'Назначение');
    add(box, 'strong', plan.path);
    add(box, 'small', 'UUID ' + plan.uuid);
    if (mirror) {
      add(box, 'p', 'Будет создано зеркало. Изменённые файлы будут обновлены. Файлы, отсутствующие в источнике, будут удалены из назначения. При сбое часть файлов уже может измениться.', 'warn');
    } else {
      add(box, 'p', 'Будет создано новое поколение. Ручной запуск не сдвигает расписание.');
      if (plan.oldest) add(box, 'p', 'После успешной публикации будет удалено старейшее поколение ' + plan.oldest + '.', 'warn');
      else add(box, 'p', 'Удаление поколений не потребуется.');
    }
    if (plan.running) add(box, 'p', 'Уже выполняется заданий — ' + plan.running + '. Параллельное копирование увеличит нагрузку на диски и сеть.', 'warn');
    add(box, 'small', 'Пустой источник будет пропущен. Закрытие страницы не остановит начатое копирование.');
    const start = add(box, 'button', mirror ? 'Запустить зеркало' : 'Создать поколение', 'primary');
    start.onclick = async () => {
      start.disabled = true;
      start.textContent = 'Запускаем…';
      let message = 'Связь потеряна. Проверьте состояние задания перед повторным запуском.';
      let ok = false;
      try {
        const reply = await fetch(url, {method: 'POST', headers: {'Content-Type': 'application/json'},
          body: JSON.stringify({plan, confirmed: true})});
        ok = reply.status === 202;
        message = ok ? 'Задание #' + job.id + ' запущено.' : await reply.text();
      } catch {
        // The server may already have accepted the backup.
      }
      if (box.isConnected && dialog.open) {
        if (ok) dialog.close();
        else box.textContent = message;
      }
      notice(message, !ok);
      if (ok) setTimeout(() => { if ($('#notice').textContent === message) notice(''); }, 5000);
      await loadJobs();
    };
  } catch (error) {
    box.textContent = error.message;
  }
}
