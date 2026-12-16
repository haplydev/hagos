import { oxfmtConfig } from '@devmoods/oxc';
import { defineConfig } from 'oxfmt';

export default defineConfig({
  ...oxfmtConfig,
  ignorePatterns: [
    ...(oxfmtConfig.ignorePatterns ?? []),
    'index.html',
    'src/template.html',
    'sw.js',
  ],
});
