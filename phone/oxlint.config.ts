import { oxlintConfig } from '@devmoods/oxc';
import { defineConfig } from 'oxlint';

export default defineConfig({
  ...oxlintConfig,
  ignorePatterns: [
    ...(oxlintConfig.ignorePatterns ?? []),
    'index.html',
    'diff.js',
  ],
});
