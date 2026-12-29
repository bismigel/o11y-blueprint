import { readFile } from 'node:fs/promises';
import { writeText } from '../schema.js';

/** Build a self-contained viewer. Input is embedded as inert JSON, not executable code. */
export async function buildViewer(blueprint, overrides, outputPath) {
  const template = await readFile(new URL('./template.html', import.meta.url), 'utf8');
  const data = JSON.stringify({ blueprint, overrides: overrides ?? {} }).replace(/</g, '\\u003c');
  await writeText(outputPath, template.replace('/*__VIEWER_DATA__*/', () => data));
}
