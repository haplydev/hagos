// A small orthographic planetarium for the Orbit demo. Everything here,
// including the stars and camera, is a function of film time.
const { cos, sin, PI } = Math;
const rad = PI / 180;
const tau = 2 * PI;

// Sample the land mask in rings of equal spacing on a sphere.
async function continents() {
  const image = new Image();
  image.src = 'land.svg';
  await image.decode();
  const map = new OffscreenCanvas(3600, 1800).getContext('2d');
  map.drawImage(image, 0, 0);
  const { data } = map.getImageData(0, 0, 3600, 1800);
  const dots = [];

  for (let lat = -89; lat <= 89; lat++) {
    const r = cos(lat * rad);
    for (let lon = -180; lon < 180; lon += 1 / r) {
      const i = Math.floor(900 - lat * 10) * 3600 + Math.floor(1800 + lon * 10);
      if (data[4 * i + 3] > 128) dots.push([r * sin(lon * rad), sin(lat * rad), r * cos(lon * rad)]);
    }
  }
  return dots;
}

export async function planetarium(canvas) {
  const ctx = canvas.getContext('2d', { alpha: false });
  const land = await continents();
  const sky = new OffscreenCanvas(canvas.width, canvas.height);
  const stars = sky.getContext('2d');
  stars.fillStyle = '#040914';
  stars.fillRect(0, 0, sky.width, sky.height);
  for (let i = 0; i < 1700; i++) {
    stars.fillStyle = i % 9 ? '#bcd5ff55' : '#ffffffaa';
    stars.fillRect((sin(i * 3.72) * 89017) % 800 + 800, (sin(i) * 73063) % 450 + 450, 1.6, 1.6);
  }

  function circle(x, y, r, fill) {
    ctx.beginPath();
    ctx.arc(x, y, r, 0, tau);
    ctx.fillStyle = fill;
    ctx.fill();
  }

  function glow(x, y, r, color) {
    const g = ctx.createRadialGradient(x, y, 0, x, y, r);
    g.addColorStop(0, color);
    g.addColorStop(1, color.slice(0, 7) + '00');
    circle(x, y, r, g);
  }

  return (t, x, y, radius, longitude, latitude) => {
    ctx.drawImage(sky, 0, 0);
    ctx.save();
    ctx.translate(x, y);
    const a = longitude * rad, b = latitude * rad;
    const ca = cos(a), sa = sin(a), cb = cos(b), sb = sin(b);
    function project([u, v, w]) {
      const z = u * sa + w * ca;
      return [radius * (u * ca - w * sa), radius * (z * sb - v * cb), z * cb + v * sb];
    }

    // A point on an inclined circular orbit, rotated about the polar axis.
    function orbit(angle, tilt, node, r) {
      const u = sin(angle) * cos(tilt), w = cos(angle);
      return project([r * (u * cos(node) + w * sin(node)), r * sin(angle) * sin(tilt),
        r * (w * cos(node) - u * sin(node))]);
    }

    function path(point, color, width) {
      ctx.beginPath();
      let drawing = false;
      for (let i = 0; i <= 360; i++) {
        const [px, py, z] = point(i * rad);
        if (z < 0 && px * px + py * py < radius * radius) {
          drawing = false;
          continue;
        }
        if (drawing) ctx.lineTo(px, py);
        else ctx.moveTo(px, py);
        drawing = true;
      }
      ctx.strokeStyle = color;
      ctx.lineWidth = width;
      ctx.stroke();
    }

    const halo = ctx.createRadialGradient(0, 0, 0, 0, 0, radius * 1.6);
    for (const [at, color] of [[0, '#0a1220'], [0.5, '#09244c'], [0.6, '#105488'],
      [0.619, '#2aa7ff'], [0.625, '#b4f4ff'], [0.631, '#339bff99'], [0.68, '#197aff38'], [1, '#104acf00']]) {
      halo.addColorStop(at, color);
    }
    circle(0, 0, radius * 1.6, halo);
    glow(-radius * 0.66, -radius * 0.71, radius * 0.88, '#339bff66');

    for (let i = 0; i < 12; i++) {
      path((f) => orbit(f, PI / 2, i * PI / 12, 1), '#68b9ff30', 1.2);
      const lat = (i - 6) * PI / 12;
      path((f) => project([cos(lat) * sin(f), sin(lat), cos(lat) * cos(f)]), '#74ddff30', 1.2);
    }
    const light = ctx.createLinearGradient(-radius, -radius, radius * 0.6, radius);
    light.addColorStop(0, '#fffffa');
    light.addColorStop(0.5, '#5abaff');
    light.addColorStop(1, '#184273');
    ctx.fillStyle = light;
    ctx.beginPath();
    for (const dot of land) {
      const [px, py, z] = project(dot);
      if (z < 0.01) continue;
      const r = radius * (0.0025 + 0.003 * z);
      ctx.moveTo(px + r, py);
      ctx.arc(px, py, r, 0, tau);
    }
    ctx.fill();

    // The selected orbit crosses Oslo at its northernmost point.
    for (let i = 9; i >= 0; i--) {
      const point = (f) => orbit(f, i ? i * 0.43 : 59.91 * rad, i ? i * 1.51 : 10.75 * rad - PI / 2, 1.1 + i * 0.021);
      path(point, i ? '#96cbf268' : '#ffba32', i ? 1.6 : 3.8);
      const pass = t < 4 ? 2.8 : 45;
      const phase = i ? i * 1.14 + t * 0.18 : PI / 2 + (t - pass) * 0.24;
      const [px, py, z] = point(phase);
      if (z < 0 && px * px + py * py < radius * radius) continue;
      glow(px, py, i ? 18 : 52, i ? '#89d9ff88' : '#ff9700bf');
      circle(px, py, i ? 4 : 11, i ? '#e4f9ff' : '#ffb000');
      if (!i) circle(px, py, 5, 'white');
    }

    const [ox, oy, oz] = orbit(PI / 2, 59.91 * rad, 10.75 * rad - PI / 2, 1);
    if (oz > 0 && t >= 40) {
      const p = t % 1;
      circle(ox, oy, 8, '#fff');
      ctx.beginPath();
      ctx.arc(ox, oy, 10 + 28 * p, 0, tau);
      ctx.strokeStyle = `rgb(255 255 255 / ${1 - p})`;
      ctx.lineWidth = 2;
      ctx.stroke();
      ctx.fillStyle = '#08101ff0';
      ctx.fillRect(ox + 16, oy - 1, 100, 44);
      ctx.font = '600 28px "IBM Plex Mono"';
      ctx.fillStyle = 'white';
      ctx.fillText('OSLO', ox + 32, oy + 30);
    }
    ctx.restore();
  };
}
