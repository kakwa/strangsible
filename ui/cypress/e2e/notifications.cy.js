// The header notification tray lists one entry per project: SSH host keys
// awaiting a decision (which link to the SSH host key management page) and
// hosts whose last run failed or was unreachable.
describe('Notification tray', () => {
  beforeEach(() => {
    cy.login()
    cy.request('POST', '/api/v1/_mock/reset-hostkeys')
    cy.visitApp('/')
  })

  const tray = () => cy.get('[data-testid="notification-tray"]')
  const bell = () => cy.get('[aria-label="Notifications"]')

  it('badges the bell with the total notification count', () => {
    // alpha and beta each hold one pending host key, and beta also has its
    // db-01 host failing: three entries in total.
    tray().should('contain.text', '3')
  })

  it('lists one entry per project and kind', () => {
    bell().click()
    cy.contains('button', '1 host key awaiting a decision in alpha')
    cy.contains('button', '1 host key awaiting a decision in beta')
    cy.contains('Failing hosts')
    cy.contains('button', 'host failing in beta')
  })

  it('opens the SSH host key management page from an entry', () => {
    bell().click()
    cy.contains('button', 'awaiting a decision in alpha').click()
    cy.location('pathname').should('eq', '/ssh/host-keys')
    cy.location('search').should('contain', 'project=alpha')
    cy.contains('Awaiting a decision').should('be.visible')
    // The popover closes once the entry is opened.
    cy.contains('SSH host keys to validate').should('not.exist')
  })

  it('opens the hosts page from a failing-hosts entry', () => {
    bell().click()
    cy.contains('button', 'host failing in beta').click()
    cy.location('pathname').should('eq', '/hosts')
    cy.location('search').should('contain', 'project=beta')
  })

  it('drops the entry once the host key is decided', () => {
    cy.request('PATCH', '/api/v1/projects/alpha/hosts/10.0.1.10', [
      { op: 'replace', path: '/status', value: 'approved' },
    ]).then(({ status }) => {
      expect(status).to.eq(200)
    })
    cy.visitApp('/')
    tray().should('contain.text', '2')
    bell().click()
    cy.contains('awaiting a decision in alpha').should('not.exist')
    cy.contains('button', '1 host key awaiting a decision in beta')
  })
})
