import './snow.css';

export function createSnow(layer) {
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)');
  let enabled = false;
  function sync() {
    const show = enabled && !document.hidden && !reduced.matches;
    if (show && !layer.childElementCount) {
      const flakes = document.createDocumentFragment();
      for (let i = 0; i < 24; i++) {
        const flake = document.createElement('i');
        flake.style.left = ((i * 37 + 3) % 100) + '%';
        flake.style.setProperty('--flake-size', (i % 3 + 2) + 'px');
        flake.style.setProperty('--drift', ((i * 19) % 62 - 30) + 'px');
        const duration = 9 + i % 7;
        flake.style.animationDuration = duration + 's';
        flake.style.animationDelay = -(i * 43 % 101) / 101 * duration + 's';
        flakes.append(flake);
      }
      layer.append(flakes);
    }
    layer.hidden = !show;
  }
  reduced.addEventListener('change', sync);
  document.addEventListener('visibilitychange', sync);
  return value => { if (value !== enabled) { enabled = value; sync(); } };
}
