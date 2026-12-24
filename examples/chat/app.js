// The example's page: the sessions table; the picked session's status, chat
// and compose box. The session is also in the address, as ?session=N.
import { post, subscribe, connection } from '/widgets/client.js';
import '/widgets/table.js';
import '/widgets/status.js';
import '/widgets/chat.js';
import '/widgets/compose.js';

const $ = (id) => document.getElementById(id);
const table = $('sessions');

function show(n) {
  for (const id of ['status', 'chat', 'compose']) $(id).session = n;
  table.selected = String(n);
  history.replaceState(null, '', '?session=' + n);
}
show(Number(new URLSearchParams(location.search).get('session')) || 1);

table.addEventListener('select', (e) => show(Number(e.detail.row.cells.n)));
$('start').addEventListener('submit', async (e) => {
  e.preventDefault();
  try {
    const s = await post('sessions', { name: e.target.elements.name.value });
    e.target.elements.name.value = '';
    table.refresh();
    show(s.n);
  } catch (err) {
    $('error').textContent = err.message;
  }
});

// The table follows the events, at most a few times a second.
let soon = 0;
subscribe((e) => {
  if (e.kind !== 'state' && e.kind !== 'reset' && e.kind !== 'name') return;
  if (!soon) soon = setTimeout(() => { soon = 0; table.refresh(); }, 150);
});
connection(({ state, error }) => {
  const c = $('connection');
  c.dataset.state = state;
  c.textContent = state === 'open' ? 'Live' : state === 'connecting' ? 'Connecting…' : 'Offline' + (error ? ': ' + error : '');
});
