// The whole of React: the library picks what it needs.
// oxlint-disable-next-line no-restricted-imports
import * as React from 'react';
import * as ReactDOM from 'react-dom';
import * as jsxRuntime from 'react/jsx-runtime';

import { type DiffLib } from './diffview';

// diff.js, the library that draws a diff. It is twice as big as the rest of
// the app, so it is loaded when you open the first diff.

declare global {
  interface Window {
    // The app's own React, which diff.js uses too (build.mjs).
    hagosReact?: Record<string, unknown>;
  }
}

let loading: Promise<DiffLib> | undefined;

function load() {
  window.hagosReact = {
    react: React,
    'react-dom': ReactDOM,
    'react/jsx-runtime': jsxRuntime,
  };
  return new Promise<DiffLib>((resolve, reject) => {
    const script = document.createElement('script');
    script.src = 'diff.js';
    script.onload = () => {
      const lib = window.hagosDiff;
      if (lib?.build === BUILD) {
        resolve(lib);
      } else {
        reject(new Error('Hagos has a new version. Reload the app.'));
      }
    };
    script.onerror = () =>
      reject(new Error('Can’t load the part that shows a diff'));
    document.head.append(script);
  }).catch((e: unknown) => {
    // The next try loads it again.
    loading = undefined;
    throw e;
  });
}

export const loadDiffLib = () => (loading ??= load());
