'use strict';

// Node.js 18+: node web/visualizer_test.cjs [--fixtures-only]
const assert = require('node:assert/strict');
const { Blob } = require('node:buffer');
const { mkdirSync, readFileSync, writeFileSync } = require('node:fs');
const path = require('node:path');
const { performance } = require('node:perf_hooks');
const { Script, createContext } = require('node:vm');

const output = path.join(__dirname, '..', 'build-verify', 'visualizer');
const coreCount = 24;
const header = ['timestamp', 'elapsed_sec', 'stage', 'target_cores',
  ...Array.from({ length: coreCount }, (_, id) => `core_${id}`)].join(',');
const model = 'Intel_Core_Ultra_9_290HX_Plus';
const driftName = `${model}_24C_Test2-5C_20261210_173045.csv`;
const stressName = `${model}_24C_Test1-24C_20261210_193045.csv`;

function writeFixture(name, start, phases, framesPerPhase, firstTarget, activeStart) {
  // Match recorder.go: 10 Hz, millisecond local timestamp with UTC offset,
  // two decimals for elapsed seconds, one for percentages, CRLF records.
  const wallStart = Date.parse(start + 'Z');
  const lines = [header];
  const values = Array(coreCount);
  for (let stage = 1; stage <= phases; stage++) {
    const target = firstTarget + stage - 1;
    for (let within = 0; within < framesPerPhase; within++) {
      const frame = (stage - 1) * framesPerPhase + within;
      const timestamp = new Date(wallStart + (frame + 1) * 100).toISOString().slice(0, -1) + '+08:00';
      const startId = activeStart(stage, within);
      for (let id = 0; id < coreCount; id++) {
        const active = (id - startId + coreCount) % coreCount < target;
        let tenths = active ? 940 + (frame * 13 + id * 17) % 61 : (frame * 7 + id * 11) % 30;
        if (!active && (frame + id * 13) % 73 === 0) tenths += 220; // Brief background activity.
        values[id] = (tenths / 10).toFixed(1);
      }
      lines.push(`${timestamp},${((frame + 1) / 10).toFixed(2)},${stage},${target},${values.join(',')}`);
    }
  }
  writeFileSync(path.join(output, name), lines.join('\r\n') + '\r\n');
}

function writeFixtures() {
  mkdirSync(output, { recursive: true });
  // Seven groups with different dwell times: exercise both pie-chart/PNG
  // “other” buckets and legible migrations between groups over time.
  const drift = [0, 1, 2, 0, 3, 1, 4, 0, 5, 6];
  writeFixture(driftName, '2026-12-10T17:29:44.900', 4, 150, 2,
    (stage, frame) => (stage - 1) * 4 + drift[Math.floor(frame / 15)]);
  writeFixture(stressName, '2026-12-10T17:30:44.900', 24, 3000, 1,
    (stage, frame) => (stage - 1 + Math.floor(frame / 100)) % coreCount);
  console.log(`Generated ${path.relative(path.dirname(__dirname), output)} fixtures: 600 and 72,000 samples.`);
}

function loadVisualizer() {
  const file = path.join(__dirname, 'visualizer.html');
  const html = readFileSync(file, 'utf8');
  const scripts = [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script\s*>/gi)];
  assert.equal(scripts.length, 1, 'Expected one inline script in the offline HTML');
  const [, attributes, js] = scripts[0];
  assert.doesNotMatch(attributes, /(?:^|\s)src\s*=/i);
  const context = createContext({ Blob, TextEncoder, TextDecoder, performance });
  // Compile exactly what ships, not a copy or a version with initReplay stripped.
  new Script(js, { filename: file }).runInContext(context);
  return new Script('({parseCSV, statsFor, drawSeries, replaySmoothedSeries, zipStore, crc32})').runInContext(context);
}

function closeTo(actual, expected) {
  assert.ok(Math.abs(actual - expected) < 1e-5, `${actual} should be near ${expected}`);
}

function groupsByID(stats) {
  return Object.fromEntries(Array.from(stats.groups, group => [group.ids.join(','), group.count]));
}

function verifyParserAndStats({ parseCSV, statsFor }) {
  const csv = '\uFEFFcore_2,"timestamp",target_cores,core_0,elapsed_sec,core_1,stage\r\n'
    + '"89","2026-12-10T15:29:59.600+08:00",1,89,0.10,89,1\r\n'
    + '30,2026-12-10T15:29:59.700+08:00,1,30,0.20,30,1\r\n'
    + '"70","2026-12-10T15:29:59.800+08:00",2,80,0.30,70,1\r\n'
    + '30,2026-12-10T15:29:59.900+08:00,2,55,0.40,49.9,1\r\n'
    + '90,2026-12-10T15:30:00.000+08:00,2,22,0.50,90,2';
  const d = parseCSV(csv, 'arbitrary.csv'); // No trailing newline; no metadata in filename.
  assert.equal(d.meta.name, 'arbitrary.csv');
  assert.equal(d.meta.model, '未知处理器');
  assert.ok(d.meta.ended.includes('15:30:00'), 'fallback end time comes from last row');
  assert.equal(d.cores.length, 3);
  assert.deepEqual(Array.from(d.time), [0.1, 0.2, 0.3, 0.4, 0.5]);
  closeTo(d.fps, 10);
  assert.deepEqual(Array.from(d.stage), [1, 1, 1, 1, 2]);
  assert.deepEqual(Array.from(d.target), [1, 1, 2, 2, 2]);
  assert.deepEqual(Array.from(d.cores, series => series[3]).map(x => +x.toFixed(1)), [55, 49.9, 30]);
  assert.deepEqual(Array.from(d.segments, ({ stage, target, start, end }) => [stage, target, start, end]),
    [[1, 1, 0, 2], [1, 2, 2, 4], [2, 2, 4, 5]]);
  closeTo(d.segments[0].from, 0);
  closeTo(d.segments[0].to, 0.2);
  closeTo(d.segments[2].to, 0.5);

  const all = statsFor(d, null, 70, 'threshold');
  assert.deepEqual(groupsByID(all), { '0,1,2': 2, '1,2': 1, '': 2 });
  assert.deepEqual(Array.from(all.hits), [2, 3, 3]);
  assert.equal(all.total, 5);
  closeTo(groupsByID(all)['0,1,2'] / all.total * 100, 40);

  const top = statsFor(d, null, 50, 'top');
  assert.deepEqual(groupsByID(top), { '0': 2, '': 1, '0,1': 1, '1,2': 1 });
  // Top-K changes membership, not each core's >= gate time share.
  assert.deepEqual(Array.from(top.hits), [3, 3, 3]);
  assert.equal(top.total, 5);
  const thresholdStage = statsFor(d, d.segments[1], 70, 'threshold');
  assert.deepEqual(groupsByID(thresholdStage), { '0,1,2': 1, '': 1 });
  assert.deepEqual(Array.from(thresholdStage.hits), [1, 1, 1]);
  assert.equal(thresholdStage.total, 2);
  const topStage = statsFor(d, d.segments[1], 50, 'top');
  assert.deepEqual(groupsByID(topStage), { '0,1': 1, '0': 1 });
  assert.deepEqual(Array.from(topStage.hits), [2, 1, 1]);
  assert.equal(topStage.total, 2);

  // Recorder rounds elapsed_sec, so duplicate timestamps remain valid samples.
  const duplicateTime = parseCSV(csv.replace(',0.20,', ',0.10,'), 'arbitrary.csv');
  assert.deepEqual(Array.from(duplicateTime.time).slice(0, 2), [0.1, 0.1]);
  const lf = csv.replaceAll('\r\n', '\n').replace(/^\uFEFF/, '');
  assert.deepEqual(Array.from(parseCSV(lf, 'arbitrary.csv').time), Array.from(d.time));

  const invalid = {
    empty: '',
    'header only': csv.split('\r\n')[0],
    'missing required column': csv.replace('target_cores', 'target'),
    'duplicate core column': csv.replace('core_2', 'core_1'),
    'noncontiguous core IDs': csv.replace('core_2', 'core_3'),
    'short row': csv.replace(',0.50,90,2', ',0.50,2'),
    'long row': csv + ',0',
    'unclosed quote': csv + '"',
    'missing timestamp': csv.replace('"2026-12-10T15:29:59.600+08:00"', ''),
    'empty numeric cell': csv.replace(',0.10,', ',,'),
    'nonfinite elapsed': csv.replace(',0.10,', ',Infinity,'),
    'negative elapsed': csv.replace(',0.10,', ',-0.01,'),
    'nonmonotonic elapsed': csv.replace(',0.40,', ',0.05,'),
    'fractional stage': csv.replace(',30,1\r\n', ',30,1.5\r\n'),
    'out-of-range stage': csv.replace(',30,1\r\n', ',30,2147483648\r\n'),
    'target exceeds core count': csv.replace(',2,22,', ',4,22,'),
    'negative usage': csv.replace(',2,22,', ',2,-0.1,'),
    'out-of-range usage': csv.replace(',2,22,', ',2,100.1,'),
    'invalid usage': csv.replace(',2,22,', ',2,n/a,'),
  };
  for (const [description, text] of Object.entries(invalid)) {
    assert.throws(() => parseCSV(text, 'invalid.csv'), undefined, `Should reject ${description}`);
  }

  // Distinguish IDs at word boundaries so a 32-bit mask cannot merge groups.
  const wideHeader = ['timestamp', 'elapsed_sec', 'stage', 'target_cores',
    ...Array.from({ length: 65 }, (_, id) => `core_${id}`)].join(',');
  const wideRows = [0, 32, 64].map((high, frame) =>
    [`2026-12-10T15:30:00.${frame}00+08:00`, (frame / 10).toFixed(2), 1, 1,
      ...Array.from({ length: 65 }, (_, id) => id === high ? 100 : 0)].join(','));
  const wide = parseCSV([wideHeader, ...wideRows].join('\n'), 'wide.csv');
  assert.deepEqual(groupsByID(statsFor(wide, null, 70, 'threshold')), { '0': 1, '32': 1, '64': 1 });
}

function verifyFixtureAndStress({ parseCSV, statsFor }) {
  const small = parseCSV(readFileSync(path.join(output, driftName), 'utf8'), driftName);
  assert.equal(small.meta.name, driftName);
  assert.equal(small.meta.model, model.replaceAll('_', ' '));
  assert.ok(small.meta.range.includes('2') && small.meta.range.includes('5'));
  assert.ok(small.meta.ended.includes('17:30:45'), 'end time must come from filename, not last sample');
  assert.equal(small.cores.length, coreCount);
  assert.equal(small.time.length, 600);
  assert.deepEqual(Array.from(small.segments, ({ stage, target, start, end }) => [stage, target, start, end]),
    [[1, 2, 0, 150], [2, 3, 150, 300], [3, 4, 300, 450], [4, 5, 450, 600]]);
  const phase = statsFor(small, small.segments[0], 70, 'threshold');
  assert.deepEqual(groupsByID(phase), { '0,1': 45, '1,2': 30, '2,3': 15, '3,4': 15, '4,5': 15, '5,6': 15, '6,7': 15 });
  assert.equal(phase.groups[0].count, 45, 'groups must be ranked by dwell time');
  assert.equal(phase.total, 150);
  closeTo(phase.groups[0].count / small.fps, 4.5);
  const top3Share = phase.groups.slice(0, 3).reduce((sum, group) => sum + group.count / phase.total, 0);
  closeTo(1 - top3Share, 0.4);
  assert.deepEqual(Array.from(phase.hits.slice(0, 9)), [45, 75, 45, 30, 30, 30, 30, 15, 0]);

  const text = readFileSync(path.join(output, stressName), 'utf8');
  const start = performance.now();
  const large = parseCSV(text, stressName);
  const parsed = performance.now();
  const all = statsFor(large, null, 70, 'threshold');
  const thresholdDone = performance.now();
  const top = statsFor(large, null, 50, 'top');
  const finished = performance.now();
  assert.equal(large.time.length, 72_000);
  assert.equal(large.cores.length, coreCount);
  assert.deepEqual(Array.from(large.cores, core => core.length), Array(coreCount).fill(72_000));
  const typed = value => Object.prototype.toString.call(value);
  assert.equal(typed(large.time), '[object Float64Array]');
  assert.equal(typed(large.stage), '[object Int32Array]');
  assert.equal(typed(large.target), '[object Int32Array]');
  assert.ok(large.cores.every(core => typed(core) === '[object Float32Array]'));
  assert.equal(large.segments.length, coreCount);
  for (const [i, { stage, target, start, end, from, to }] of large.segments.entries()) {
    assert.deepEqual([stage, target, start, end], [i + 1, i + 1, i * 3000, (i + 1) * 3000]);
    closeTo(from, i * 300);
    closeTo(to, (i + 1) * 300);
  }
  closeTo(large.fps, 10);
  closeTo(large.time.at(-1), 7200);
  const last = Array.from({ length: 24 }, (_, i) => i).join(',');
  for (const result of [all, top]) {
    assert.equal(result.total, 72_000);
    assert.equal(result.groups.reduce((sum, group) => sum + group.count, 0), 72_000);
    assert.equal(result.hits.reduce((sum, hits) => sum + hits, 0), 900_000);
    assert.equal(groupsByID(result)[last], 3000);
  }
  const time = ms => `${ms.toFixed(1)} ms`;
  console.log(`72,000 × 24: parse ${time(parsed - start)}, threshold ${time(thresholdDone - parsed)}, Top-K ${time(finished - thresholdDone)}.`);
  assert.ok(parsed - start < 1500, '72,000 × 24 CSV parse must complete in under 1.5 s');
}

function verifyChartData({ drawSeries, replaySmoothedSeries }) {
  const d = {time: Float64Array.of(0, 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, 0.7),
    cores: [Float32Array.of(50, 95, 4, 50, 50, 7, 91, 50)],
    segments: [{start: 0, end: 4}, {start: 4, end: 8}]};
  const vertices = [];
  const ctx = {save() {}, restore() {}, beginPath() {}, rect() {}, clip() {}, setLineDash() {},
    moveTo(x, y) { vertices.push([x, y]); }, lineTo(x, y) { vertices.push([x, y]); }, stroke() {}};
  const style = () => ({alpha: 1, color: 'blue', width: 1});
  drawSeries(ctx, d, d.cores, {from: 0, to: 0.7}, {x: 0, y: 0, w: 2, h: 100}, style);
  assert.deepEqual(vertices.slice(1, -1), [[0.5, 5], [0.5, 96], [1.5, 93], [1.5, 9]],
    'each pixel column preserves both extrema in sample order');
  const smooth = replaySmoothedSeries({...d, cores: [Float32Array.of(0,0,0,0,100,100,100,100)]}, 0.5);
  assert.deepEqual(Array.from(smooth[0]), [0,0,0,0,100,100,100,100], 'smoothing must not bleed across stages');
}

// Independent, bit-at-a-time reflected IEEE CRC-32 (no production lookup table).
function referenceCRC(bytes) {
  let remainder = 0xffffffff;
  for (const byte of bytes) {
    remainder ^= byte;
    for (let bit = 0; bit < 8; bit++) {
      remainder = (remainder >>> 1) ^ ((remainder & 1) ? 0xedb88320 : 0);
    }
  }
  return (~remainder) >>> 0;
}

async function verifyZip({ zipStore, crc32 }) {
  const expected = [
    { name: 'stage-1.png', bytes: Buffer.from('123456789') },
    { name: '阶段-2.png', bytes: Buffer.from(Array.from({ length: 256 }, (_, i) => i)) },
  ];
  assert.equal(referenceCRC(expected[0].bytes), 0xcbf43926);
  assert.equal(crc32(expected[0].bytes), 0xcbf43926);
  for (const { bytes } of expected) assert.equal(crc32(bytes), referenceCRC(bytes));
  const archive = await zipStore(expected.map(({ name, bytes }) => ({ name, blob: new Blob([bytes]) })));
  const zip = Buffer.from(await archive.arrayBuffer());

  // Read central directory independently, then follow each entry's offset into
  // its local header. Check both sets of CRCs against the stored payload itself.
  const end = zip.length - 22;
  assert.equal(zip.readUInt32LE(end), 0x06054b50, 'end-of-central-directory signature');
  assert.equal(zip.readUInt32LE(end + 4), 0, 'single-disk archive');
  assert.equal(zip.readUInt16LE(end + 8), expected.length);
  assert.equal(zip.readUInt16LE(end + 10), expected.length);
  assert.equal(zip.readUInt16LE(end + 20), 0, 'archive comment length');
  const directoryStart = zip.readUInt32LE(end + 16);
  assert.equal(directoryStart + zip.readUInt32LE(end + 12), end);
  let central = directoryStart;
  let nextLocal = 0;
  for (const entry of expected) {
    assert.equal(zip.readUInt32LE(central), 0x02014b50, 'central entry signature');
    const flags = zip.readUInt16LE(central + 8);
    assert.equal(flags & 0x9, 0, 'no encryption or data descriptor');
    if (/[^\x00-\x7f]/.test(entry.name)) assert.ok(flags & 0x800, 'UTF-8 filename flag');
    assert.equal(zip.readUInt16LE(central + 10), 0, 'central compression method is Store');
    const size = zip.readUInt32LE(central + 24);
    assert.equal(size, entry.bytes.length);
    assert.equal(zip.readUInt32LE(central + 20), size, 'Store does not change size');
    const nameSize = zip.readUInt16LE(central + 28);
    const name = zip.subarray(central + 46, central + 46 + nameSize);
    assert.equal(name.toString('utf8'), entry.name);
    assert.equal(zip.readUInt16LE(central + 34), 0, 'local entry is on the only disk');

    const local = zip.readUInt32LE(central + 42);
    assert.equal(local, nextLocal, 'local records must not overlap');
    assert.equal(zip.readUInt32LE(local), 0x04034b50, 'local entry signature');
    assert.equal(zip.readUInt16LE(local + 6), flags);
    assert.equal(zip.readUInt16LE(local + 8), 0, 'local compression method is Store');
    assert.equal(zip.readUInt32LE(local + 18), size);
    assert.equal(zip.readUInt32LE(local + 22), size);
    assert.equal(zip.readUInt16LE(local + 26), nameSize);
    assert.deepEqual(zip.subarray(local + 30, local + 30 + nameSize), name);
    const dataStart = local + 30 + nameSize + zip.readUInt16LE(local + 28);
    nextLocal = dataStart + size;
    const data = zip.subarray(dataStart, nextLocal);
    assert.deepEqual(data, entry.bytes);
    const crc = referenceCRC(data);
    assert.equal(zip.readUInt32LE(local + 14), crc, 'local CRC-32');
    assert.equal(zip.readUInt32LE(central + 16), crc, 'central CRC-32');
    central += 46 + nameSize + zip.readUInt16LE(central + 30) + zip.readUInt16LE(central + 32);
  }
  assert.equal(nextLocal, directoryStart);
  assert.equal(central, end);
}

async function main() {
  writeFixtures();
  if (process.argv.includes('--fixtures-only')) return;
  const api = loadVisualizer();
  verifyParserAndStats(api);
  verifyFixtureAndStress(api);
  verifyChartData(api);
  await verifyZip(api);
  console.log('Inline JS syntax, CSV parsing, group statistics, chart data, stress timing and Store ZIP/CRC-32 checks passed.');
}

// Export the promise so environments embedding Bun can await exactly the same run.
module.exports = main();
if (require.main === module) {
  module.exports.catch(error => {
    console.error(error);
    process.exitCode = 1;
  });
}
