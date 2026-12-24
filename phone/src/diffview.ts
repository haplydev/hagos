// The start of diff.js: what the app (difflib.ts) takes from the library that
// draws a diff. build.mjs makes it a file of its own.
import { parsePatchFiles } from '@pierre/diffs';
import { CodeView } from '@pierre/diffs/react';

const lib = { build: BUILD, parsePatchFiles, CodeView };
export type DiffLib = typeof lib;

declare global {
  interface Window {
    hagosDiff?: DiffLib;
  }
}
window.hagosDiff = lib;
