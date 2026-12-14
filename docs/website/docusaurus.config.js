// @ts-check
const { themes } = require('prism-react-renderer');

// Filled in by the async config function below.
const beforeDefaultRemarkPlugins = [];

/** @type {import('@docusaurus/types').Config} */
const config = {
  title: 'Strangsible',
  tagline: 'Strangsible: an Ansible Control Server.',
  favicon: 'img/favicon.svg',
  url: 'https://kakwa.github.io',
  baseUrl: '/strangsible/',
  organizationName: 'kakwa',
  projectName: 'strangsible',
  trailingSlash: false,

  onBrokenLinks: 'warn',
  markdown: {
    mermaid: true,
    hooks: {
      onBrokenMarkdownLinks: 'warn',
    },
  },
  themes: ['@docusaurus/theme-mermaid'],

  i18n: {
    defaultLocale: 'en',
    locales: ['en'],
  },

  presets: [
    [
      'classic',
      /** @type {import('@docusaurus/preset-classic').Options} */ ({
        docs: {
          path: '..',
          exclude: ['website/**'],
          routeBasePath: 'docs',
          sidebarPath: require.resolve('./sidebars.js'),
          editUrl: 'https://github.com/kakwa/strangsible/edit/main/docs/',
          showLastUpdateTime: false,
          // "next" is published from main; tagged releases become versioned docs.
          includeCurrentVersion: true,
          beforeDefaultRemarkPlugins,
        },
        blog: false,
        theme: {
          customCss: require.resolve('./src/css/custom.css'),
        },
      }),
    ],
  ],

  // Build-time, fully static full-text search (no server / third-party index).
  plugins: [
    './plugins/mermaid-standalone',
    [
      'docusaurus-plugin-pagefind',
      {
        forceLanguage: 'en',
      },
    ],
  ],

  themeConfig:
    /** @type {import('@docusaurus/preset-classic').ThemeConfig} */ ({
      image: 'img/strangsible_logo.svg',
      navbar: {
        title: 'Strangsible',
        logo: {
          alt: 'Strangsible logo',
          src: 'img/strangsible_logo.svg',
        },
        items: [
          {
            type: 'docSidebar',
            sidebarId: 'docsSidebar',
            position: 'left',
            label: 'Documentation',
          },
          {
            type: 'docsVersionDropdown',
            position: 'right',
          },
          {
            href: 'https://github.com/kakwa/strangsible',
            label: 'GitHub',
            position: 'right',
          },
        ],
      },
      footer: {
        style: 'dark',
        links: [],
        // The theme injects this string as raw HTML, so angle brackets must
        // be written as entities: a literal "<" breaks the HTML parser and
        // fails the production build.
        copyright: `Copyright © ${new Date().getFullYear()} kakwalab &lt; carpentier.pf AT gmail.com &gt; GPL-3.0-or-later. · <a href="https://github.com/kakwa/strangsible" target="_blank" rel="noopener noreferrer">GitHub</a>`,
      },
      mermaid: {
        // Render diagrams at their intrinsic size instead of squeezing them
        // into the content column; wide diagrams (e.g. the database schema)
        // then scroll horizontally and can be opened at full scale.
        // Note: mermaid's ER renderer reads useMaxWidth from its own `er`
        // section, so it has to be set there as well.
        //options: {
        //  useMaxWidth: false,
        //  er: {
        //    useMaxWidth: false,
        //  },
        //},
      },
      prism: {
        theme: themes.github,
        darkTheme: themes.dracula,
        additionalLanguages: ['bash', 'yaml', 'json', 'go', 'ini', 'hcl'],
      },
    }),
};

// remark-github-admonitions-to-directives is ESM-only, while this config is
// CommonJS, so load it dynamically. Docusaurus supports async config functions.
module.exports = async () => {
  const { default: remarkGithubAdmonitionsToDirectives } = await import(
    'remark-github-admonitions-to-directives'
  );
  beforeDefaultRemarkPlugins.push(remarkGithubAdmonitionsToDirectives);

  return config;
};
