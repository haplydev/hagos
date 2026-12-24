import { oxfmtConfig } from '@devmoods/oxc';
import { defineConfig } from 'oxfmt';

export default defineConfig({
  ...oxfmtConfig,
  ignorePatterns: [
    ...(oxfmtConfig.ignorePatterns ?? []),
    'index.html',
    'diff.js',
    'src/template.html',
    'sw.js',
  ],
});
