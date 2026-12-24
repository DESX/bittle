import '/widgets/table.js';

const table = document.getElementById('table');
table.addEventListener('select', (e) => {
  document.getElementById('picked').textContent = `Selected ${e.detail.id}: ${e.detail.row.cells.name}`;
});
