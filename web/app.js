const el = id => document.getElementById(id);
const clock = new Intl.DateTimeFormat('id-ID', { timeStyle: 'medium' });
const date = new Intl.DateTimeFormat('id-ID', { dateStyle: 'medium' });
let selected, latest, etag, pending, mode = 'trace';

async function inspect() {
  pending?.abort();
  pending = new AbortController();
  const {signal} = pending;
  el('data').textContent = '';
  try {
    const response = await fetch(`/jobs/${selected}/${mode}`, {signal});
    if (!response.ok) throw Error('Struk tidak tersedia.');
    const text = await response.text();
    if (signal.aborted) return;
    el('data').textContent = (response.headers.has('X-Preview-Limit') ? '32 KiB pertama. Unduh RAW untuk data lengkap.\n\n' : '') + (text || 'Tidak ada teks.');
    el('data').scrollTo(0,0);
  } catch (e) { if (!signal.aborted) el('data').textContent = e.message; }
}
function select(job) {
  selected = job?.ID ?? 'sample';
  for (const b of el('jobs').querySelectorAll('button')) b.setAttribute('aria-current', b.dataset.id === selected);
  el('title').textContent = job ? `${job.Source} · ${clock.format(new Date(job.Time))}` : 'Contoh struk';
  el('size').textContent = job ? `${job.Size} byte` : 'Contoh';
  el('receipt').src = `/jobs/${selected}/png`;
  for (const type of ['png','raw']) {
    el(type).href = `/jobs/${selected}/${type}`;
    el(type).download = `${selected}.${type === 'raw' ? 'bin' : type}`;
  }
  document.querySelector('.bench').scrollTo(0,0);
  inspect();
}
function show({jobs, endpoints, paper, testTCP, bluetooth}) {
  jobs ??= [];
  el('width').textContent = `${paper} mm`;
  el('paper').classList.toggle('wide',paper === 80);
  el('connections').textContent = endpoints.join('\n');
  el('test').textContent = testTCP ? 'Uji cetak TCP' : 'Uji pratinjau';
  if (bluetooth && el('bt').hidden) { el('bt').hidden = false; btRefresh(); }
  el('count').textContent = `(${jobs.length})`;
  const follow = selected === undefined || selected === 'sample' || selected === latest;
  latest = jobs[0]?.ID;
  const list = el('jobs');
  const keepFocus = list.contains(document.activeElement);
  list.replaceChildren();
  if (!jobs.length) {
    const note = document.createElement('p');
    note.textContent = 'Belum ada struk. Kirim dari aplikasi kasir atau coba tombol uji cetak.';
    list.append(note);
  }
  for (const job of jobs) {
    const b = document.createElement('button');
    b.dataset.id = job.ID;
    b.onclick = () => select(job);
    const time = document.createElement('time');
    time.dateTime = job.Time;
    time.textContent = clock.format(new Date(job.Time));
    const detail = document.createElement('small');
    detail.textContent = `${date.format(new Date(job.Time))} · ${job.Size} byte`;
    b.append(job.Source,time,detail);
    list.append(b);
  }
  select((!follow && jobs.find(job => job.ID === selected)) || jobs[0]);
  if (keepFocus) list.querySelector('[aria-current=true]')?.focus();
}
function status(message, style) {
  el('status').textContent = message;
  el('status').className = style;
}
async function refresh() {
  try {
    const r = await fetch('/state',{headers: etag ? {'If-None-Match':etag} : {}});
    if (r.status !== 304) {
      if (!r.ok) throw Error();
      show(await r.json());
      etag = r.headers.get('ETag');
    }
    status('Terhubung','online');
    el('test').disabled = false;
  } catch {
    status('Koneksi terputus','error');
    el('test').disabled = true;
    etag = null;
  }
  setTimeout(refresh, 1000);
}
let btTimer, btSeen = '', btBusy = 0;
const btError = message => { el('bt-error').textContent = message; };
async function btPost(path, body) {
  btBusy++;
  try {
    const r = await fetch(path, {method: 'POST', headers: {'X-Thermal': 'control', 'Content-Type': 'application/json'}, body: JSON.stringify(body)});
    if (!r.ok) throw Error((await r.text()).trim() || 'Gagal');
    btError('');
  } catch (e) { btError(e.message); }
  finally { btBusy--; }
  btRefresh();
}
function btDevice(d) {
  const li = document.createElement('li');
  const name = document.createElement('b');
  name.textContent = d.name;
  const info = document.createElement('small');
  for (const [on, text] of [[d.paired && d.bonded, 'Terpairing'], [d.paired && !d.bonded, 'Pairing belum lengkap'], [d.trusted, 'Dipercaya'], [d.connected, 'Terhubung']]) {
    if (!on) continue;
    const s = document.createElement('span');
    s.className = 'on';
    s.textContent = text;
    info.append(s);
  }
  const addr = document.createElement('span');
  addr.textContent = d.address;
  info.append(addr);
  if (d.status) {
    const s = document.createElement('span');
    s.textContent = d.status === 'pairing' ? 'Memasangkan…' : d.status;
    info.append(s);
  }
  const row = document.createElement('div');
  row.className = 'row';
  const actions = [];
  if (!d.paired) actions.push(['pair', 'Pairing']);
  else actions.push(d.trusted ? ['untrust', 'Cabut percaya'] : ['trust', 'Percayai']);
  if (d.connected) actions.push(['disconnect', 'Putuskan']);
  if (d.paired || d.trusted) actions.push(['remove', 'Lupakan']);
  for (const [action, label] of actions) {
    const b = document.createElement('button');
    b.textContent = label;
    b.disabled = d.status === 'pairing';
    if (action === 'remove') b.className = 'danger';
    b.onclick = () => btPost('/bt/device', {address: d.address, action});
    row.append(b);
  }
  li.append(name, info, row);
  return li;
}
function btShow(st) {
  const a = st.adapter;
  el('bt-info').textContent = `${a.alias} · ${a.address}${a.powered ? '' : ' · mati'}`;
  el('bt-class').hidden = a.printerClass;
  el('bt-disc').checked = a.discoverable;
  el('bt-pair').checked = a.pairable;
  el('bt-auto').checked = st.autoAccept;
  el('bt-auto-hint').hidden = !st.autoAccept;
  if (document.activeElement !== el('bt-alias')) el('bt-alias').value = a.alias;
  el('bt-scan').textContent = a.discovering ? 'Mencari…' : 'Cari perangkat';
  el('bt-scan').disabled = a.discovering;
  const key = JSON.stringify(st.devices);
  if (key === btSeen) return;
  btSeen = key;
  const list = el('bt-devices');
  const focused = document.activeElement?.closest('#bt-devices li');
  const index = focused ? [...list.children].indexOf(focused) : -1;
  const items = st.devices.map(btDevice);
  if (!items.length) {
    const li = document.createElement('li');
    li.textContent = 'Belum ada perangkat. Pairing dari Android, atau tekan Cari perangkat.';
    li.className = 'empty';
    items.push(li);
  }
  list.replaceChildren(...items);
  if (index >= 0) list.children[Math.min(index, list.children.length - 1)]?.querySelector('button:not(:disabled)')?.focus();
}
async function btRefresh() {
  clearTimeout(btTimer);
  if (!btBusy) {
    try {
      const r = await fetch('/bt');
      if (!r.ok) throw Error((await r.text()).trim());
      btShow(await r.json());
      if (el('bt-error').textContent.startsWith('Bluetooth:')) btError('');
    } catch (e) { btError(`Bluetooth: ${e.message}`); }
  }
  btTimer = setTimeout(btRefresh, 2000);
}
for (const [id, field] of [['bt-disc', 'discoverable'], ['bt-pair', 'pairable'], ['bt-auto', 'autoAccept']]) {
  el(id).onchange = () => btPost('/bt/adapter', {[field]: el(id).checked});
}
el('bt-scan').onclick = () => btPost('/bt/adapter', {scan: true});
el('bt-name').onsubmit = e => {
  e.preventDefault();
  btPost('/bt/adapter', {alias: el('bt-alias').value});
};
for (const b of el('modes').children) b.onclick = () => {
  for (const other of el('modes').children) other.setAttribute('aria-pressed',other === b);
  mode = b.dataset.mode;
  inspect();
};
el('test').onclick = async () => {
  el('test').disabled = true;
  try {
    const r = await fetch('/sample',{method:'POST',headers:{'X-Thermal':'sample'}});
    if (!r.ok) throw Error(await r.text());
    selected = latest;
  } catch (e) { status(`Gagal: ${e.message}`,'error'); }
};
refresh();
