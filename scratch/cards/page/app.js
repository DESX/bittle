import '/widgets/chat.js'; import '/widgets/compose.js'; import '/widgets/settings.js'; import '/widgets/new-session.js'; import '/cards.js';
const show = (n) => { for (const t of ['x-cards', 'bittle-chat', 'bittle-compose']) document.querySelector(t).session = n; document.getElementById('own').setAttribute('session', n); };
document.getElementById('new').addEventListener('started', (e) => show(e.detail.n));
show(1);
