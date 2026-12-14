// UI auth: an unauthenticated visitor sees the login screen, a wrong
// password shows the server's error, and a successful login reveals the app
// with a log-out button in the navbar. What the screen offers is decided by
// the server's enabled backends (GET /api/v1/login/methods): the mock
// defaults to local-only, and the specs below stub other combinations. All
// auth calls go to the versioned /api/v1 endpoints.
describe('Auth', () => {
  it('shows the login screen without a session', () => {
    cy.intercept('GET', '/api/v1/me').as('me')
    cy.visit('/')
    cy.wait('@me')
    cy.contains('h3', 'strangsible')
    cy.contains('label', 'Username')
    cy.contains('label', 'Password')
    cy.contains('button', 'Sign in')
  })

  it('rejects a wrong password', () => {
    cy.intercept('POST', '/api/v1/login').as('login')
    cy.visit('/')
    cy.get('input').eq(0).type('admin')
    cy.get('input').eq(1).type('nope')
    cy.contains('button', 'Sign in').click()
    cy.wait('@login')
    cy.contains('Sign in failed')
    cy.contains('invalid username or password')
    // still on the login screen
    cy.contains('button', 'Sign in')
  })

  it('logs in and logs out', () => {
    cy.intercept('POST', '/api/v1/logout').as('logout')
    cy.visit('/')
    cy.get('input').eq(0).type('admin')
    cy.get('input').eq(1).type('secret')
    cy.contains('button', 'Sign in').click()

    cy.get('h4').contains('Dashboard').should('be.visible')
    cy.contains('a,button', 'Logout')

    cy.contains('a,button', 'Logout').click()
    cy.wait('@logout')
    cy.contains('button', 'Sign in')
  })

  it('sends ldap credentials to the ldap endpoint, not the local one', () => {
    cy.intercept('GET', '/api/v1/login/methods', { methods: ['local', 'ldap'] })
    cy.intercept('POST', '/api/v1/login/ldap').as('ldapLogin')
    cy.visit('/')
    // switch to the LDAP backend, then submit. The segmented control adds
    // hidden radio inputs before the text fields, so address the text fields
    // by excluding radios rather than by raw index.
    cy.contains('label', 'LDAP').click()
    cy.get('input:not([type="radio"])').eq(0).type('admin')
    cy.get('input:not([type="radio"])').eq(1).type('secret')
    cy.contains('button', 'Sign in').click()
    cy.wait('@ldapLogin')
  })

  it('hides the password form and offers a redirect when only oauth2 is on', () => {
    cy.intercept('GET', '/api/v1/login/methods', { methods: ['oauth2'] })
    cy.visit('/')
    cy.contains('button', 'Sign in with OAuth2')
    cy.get('input[type="password"]').should('not.exist')
  })

  it('offers a backend switch when local and ldap are both enabled', () => {
    cy.intercept('GET', '/api/v1/login/methods', { methods: ['local', 'ldap'] })
    cy.visit('/')
    cy.contains('label', 'Local account')
    cy.contains('label', 'LDAP')
    cy.get('input[type="password"]').should('exist')
  })
})
