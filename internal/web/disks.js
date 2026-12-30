const $ = selector => document.querySelector(selector);
const body = $('tbody');
const statusLine = $('[role=status]');
const alertLine = $('[role=alert]');
const dialog = $('dialog');
const points = $('#points');
const input = $('input');
let selected;

function size(value) {
  if (value == null) return '—';
  const units = ['Б', 'КиБ', 'МиБ', 'ГиБ', 'ТиБ', 'ПиБ'];
  let i = 0;
  while (value >= 1024 && i < units.length - 1) { value /= 1024; i++; }
  return value.toLocaleString('ru', {maximumFractionDigits: 1}) + ' ' + units[i];
}

function add(parent, tag, text, style = '') {
  const node = document.createElement(tag);
  node.textContent = text;
  node.className = style;
  parent.append(node);
  return node;
}

function render(d, data) {
  const row = body.insertRow();
  const device = row.insertCell();
  add(device, 'strong', d.partition);
  add(device, 'small', d.uuid);
  for (const text of [d.label || '—', size(d.size_bytes), size(d.free), d.mountpoint || 'Не смонтирован']) {
    row.insertCell().textContent = text;
  }
  const state = row.insertCell();
  if (d.in_fstab == null) add(state, 'span', 'fstab недоступен', 'warn');
  else if (d.in_fstab) add(state, 'span', 'Есть запись в fstab', 'ok');
  else add(state, 'span', d.mountpoint ? 'Временный · нет в fstab' : 'Нет записи в fstab', 'warn');
  if (data.locked) add(state, 'span', 'PBS не проверен');
  if (d.pbs) add(state, 'span', 'Хранилище PBS');
  if (d.busy) add(state, 'span', 'Занят', 'warn');
  if (d.schedules.length) {
    const details = add(state, 'details', '');
    add(details, 'summary', 'Расписания · ' + d.schedules.length).title = d.schedules.join('\n');
    for (const name of d.schedules) add(details, 'small', name);
  }
  const action = row.insertCell();
  if (data.locked || d.in_fstab !== false || d.pbs) { action.textContent = '—'; return; }
  const button = add(action, 'button', d.mountpoint ? 'Отмонтировать' : 'Монтировать');
  button.disabled = d.busy;
  button.onclick = () => {
    if (d.mountpoint && !d.ids.length) return change(d);
    selected = d;
    $('#title').textContent = d.mountpoint ? 'Отмонтировать ' + d.mountpoint + '?' : 'Монтирование диска';
    $('#device').textContent = [d.partition, d.label, size(d.size_bytes)].filter(Boolean).join(' · ');
    $('fieldset').hidden = $('fieldset').disabled = !!d.mountpoint;
    $('#warning').textContent = '';
    if (d.mountpoint) {
      add($('#warning'), 'strong', 'До повторного монтирования не смогут выполняться задания по расписанию');
      for (const name of d.schedules) add($('#warning'), 'div', name);
    } else {
      points.replaceChildren();
      for (const name of data.points || []) points.add(new Option('/mnt/' + name, name));
      points.add(new Option('Создать новую папку', ''));
      input.value = '';
      points.onchange();
    }
    $('button[type=submit]').textContent = button.textContent;
    dialog.showModal();
  };
}

points.onchange = () => { $('#new').hidden = input.disabled = !!points.value; };
$('#cancel').onclick = () => dialog.close();
$('form').onsubmit = event => {
  event.preventDefault();
  dialog.close();
  change(selected);
};

async function change(d) {
  $('#refresh').disabled = true;
  body.replaceChildren();
  statusLine.hidden = false;
  statusLine.textContent = 'Выполняется операция…';
  let error = '';
  try {
    const response = await fetch('/api/disks/' + (d.mountpoint ? 'unmount' : 'mount'), {
      method: 'POST', headers: {'Content-Type': 'application/json'},
      body: JSON.stringify(d.mountpoint ? {uuid:d.uuid, confirm:d.ids} : {uuid:d.uuid, name:points.value || input.value})
    });
    if (!response.ok) error = await response.text();
  } catch { error = 'Связь прервана. Проверьте состояние диска.'; }
  await refresh(error);
}

async function refresh(error = '') {
  $('#refresh').disabled = true;
  body.replaceChildren();
  alertLine.textContent = error;
  statusLine.hidden = false;
  statusLine.textContent = 'Загрузка дисков…';
  try {
    const response = await fetch('/api/disks');
    if (!response.ok) throw new Error(await response.text());
    const data = await response.json();
    for (const d of data.disks) render(d, data);
    for (const warning of data.warnings || []) add(alertLine, 'div', warning);
    statusLine.hidden = data.disks.length > 0;
    statusLine.textContent = 'Подходящих дисков нет';
  } catch (e) { statusLine.textContent = 'Не удалось обновить список. ' + e.message; }
  finally { $('#refresh').disabled = false; }
}
$('#refresh').onclick = () => refresh();
refresh();
