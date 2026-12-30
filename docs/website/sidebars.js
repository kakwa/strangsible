// @ts-check

/** @type {import('@docusaurus/plugin-content-docs').SidebarsConfig} */
const sidebars = {
  docsSidebar: [
    'index',
    {
      type: 'category',
      label: 'Strangsible Setup',
      collapsed: false,
      items: [
        'howto-server-setup',
        'howto-project-setup',
        'howto-auth',
        'howto-local-auth',
        'howto-oidc-auth',
        'howto-ldap-auth',
        'howto-ssh',
        'howto-ssh-host-keys',
        'howto-ssh-static-deploy-keys',
        'howto-ssh-shortlived-certificates',
        'howto-secrets',
        'howto-facts',
        'howto-sandbox-troubleshooting',
      ],
    },
    {
      type: 'category',
      label: 'Deployment Examples',
      collapsed: false,
      items: [
        'demo-setup',
        'base-prod-setup',
      ],
    },
    {
      type: 'category',
      label: 'Reference',
      collapsed: false,
      items: [
        'reference-cli',
        'reference-server-yml',
        'reference-project-yml',
        'reference-strangsible-yml',
        'reference-ssh',
        'reference-secrets',
        'reference-api',
        'problems',
      ],
    },
    {
      type: 'category',
      label: 'Internals',
      collapsed: false,
      items: [
        'internals/int-architecture',
        'internals/int-code-layout',
        'internals/int-database-schema',
        'internals/int-api-pagination',
      ],
    },
  ],
};

module.exports = sidebars;
