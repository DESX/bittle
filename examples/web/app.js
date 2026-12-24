// The example's page: the sessions table, the status of the one picked, and
// its actions, all through client.js.
import { get, post, subscribe, connection } from '/widgets/client.js';
import '/widgets/table.js';
import '/widgets/status.js';

const $ = (id) => document.getElementById(id);
const table = $('sessions');
const status = $('status');
const detail = $('detail');
let current = null; // the picked session, as web last showed it

function problem(err) { $('error').textContent = err ? err.message || String(err) : ''; }

// act runs one action and shows what went wrong.
async function act(fn) {
  try {
    problem(null);
    const s = await fn();
    if (s && s.id && current && s.id === current.id) show(s);
    table.refresh();
    return s;
  } catch (err) {
    problem(err);
  }
}

function show(s) {
  current = s;
  if (s) {
    detail.removeAttribute('data-none');
    status.session = s.n;
    $('hide').textContent = s.hidden ? 'Show' : 'Hide';
  } else detail.setAttribute('data-none', '');
}
show(null);

table.addEventListener('select', (e) => act(async () => {
  const s = await get(`sessions/${e.detail.id}`);
  show(s);
  $('rename').elements.name.value = s.name;
  $('move').elements.folder.value = s.folder;
}));

function form(id, fn) {
  $(id).addEventListener('submit', (e) => {
    e.preventDefault();
    act(() => fn(e.target.elements));
  });
}
form('start', async (f) => {
  const s = await post('sessions', { name: f.name.value, folder: f.folder.value });
  f.name.value = '';
  show(s);
  table.selected = s.id;
  return s;
});
form('send', async (f) => {
  const text = f.text.value;
  f.text.value = '';
  try {
    return await post(`sessions/${current.n}/send`, { text });
  } catch (err) {
    f.text.value = text; // the text comes back if the send fails
    throw err;
  }
});
form('rename', (f) => post(`sessions/${current.n}/rename`, { name: f.name.value }));
form('move', (f) => post(`sessions/${current.n}/move`, { folder: f.folder.value }));
$('stop').addEventListener('click', () => act(() => post(`sessions/${current.n}/stop`)));
$('hide').addEventListener('click', () => act(() => post(`sessions/${current.n}/hide`, { hidden: !current.hidden })));
$('hidden').addEventListener('change', (e) => table.setAttribute('src', '/api/sessions' + (e.target.checked ? '?hidden=1' : '')));

// The table follows the events, at most a few times a second.
let soon = 0;
subscribe((e) => {
  if (e.kind === 'part' || e.kind === 'events' || e.kind === 'kernel') return;
  if (!soon) soon = setTimeout(() => { soon = 0; table.refresh(); }, 150);
});
connection(({ state, error }) => {
  const c = $('connection');
  c.dataset.state = state;
  c.textContent = state === 'open' ? 'Live' : state === 'connecting' ? 'Connecting…' : 'Offline' + (error ? ': ' + error : '');
});
