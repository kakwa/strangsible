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
        {
          type: 'category',
          label: 'Operator Authentication',
          link: { type: 'doc', id: 'howto-auth' },
          items: [
            'howto-local-auth',
            'howto-oidc-auth',
            'howto-ldap-auth',
          ],
        },
        {
          type: 'category',
          label: 'SSH set up',
          link: { type: 'doc', id: 'howto-ssh' },
          items: [
            'howto-ssh-host-keys',
            'howto-ssh-host-certificates',
            'howto-ssh-static-deploy-keys',
            'howto-ssh-shortlived-certificates',
          ],
        },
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
        {
          type: 'category',
          label: 'Configuration Files',
          items: [
            'reference-server-yml',
            'reference-project-yml',
            'reference-strangsible-yml',
          ],
        },
        'reference-ssh',
        'reference-secrets',
        'reference-api',
        'internals/int-api-pagination',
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
        'internals/int-development',
      ],
    },
  ],
};

module.exports = sidebars;
