import { readFile } from 'node:fs/promises';
import { writeText } from '../schema.js';

/** Build a self-contained viewer. Input is embedded as inert JSON, not executable code. */
export async function buildViewer(blueprint, overrides, outputPath) {
  const [template, css] = await Promise.all(['template.html','style.css']
    .map(file => readFile(new URL(file, import.meta.url), 'utf8')));
  const data = JSON.stringify({ blueprint, overrides: overrides ?? {} }).replace(/</g, '\\u003c');
  await writeText(outputPath, template.replace('/*__VIEWER_STYLE__*/', () => css).replace('/*__VIEWER_DATA__*/', () => data));
}
