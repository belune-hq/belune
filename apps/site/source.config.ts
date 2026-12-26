import { defineConfig } from 'fumadocs-mdx/config';
import { rehypeCodeDefaultOptions } from 'fumadocs-core/mdx-plugins';
import { caddyfile } from './lib/caddyfile';

// Global MDX options only. Since fumadocs-mdx 16 the docs collection itself is
// defined with the Macro API in src/lib/source.tsx (defineDocs moved to
// fumadocs-mdx/macro), so this file no longer declares any collection.
export default defineConfig({
  mdxOptions: {
    // Preload every language used in the docs so Shiki has the grammar at
    // build time (the default bundle is minimal and lazy-loads nothing here).
    rehypeCodeOptions: {
      ...rehypeCodeDefaultOptions,
      langs: ['bash', 'ini', 'dockerfile', 'json', 'yaml', 'sql', 'ts', 'tsx', caddyfile],
    },
  },
});
