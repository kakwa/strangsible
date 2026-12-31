describe('Webhooks page and Last Task Changes tabs', () => {
  beforeEach(() => {
    cy.login()
    cy.visit('/')
  })

  it('shows git sync webhook instructions, creates a token, and lists events', () => {
    cy.contains('Webhooks').click()
    cy.contains('Git Sync Webhook Setup').should('be.visible')
    cy.contains('/api/v1/projects/').should('be.visible')
    cy.contains('Last Webhook Events').should('be.visible')
    cy.contains('abc123456789').should('be.visible')
    cy.contains('git fetch failed').should('be.visible')

    cy.get('input[aria-label="Webhook key name"]').type('ci-hook')
    cy.contains('button', 'Create webhook key').click()
    cy.contains('Webhook key "ci-hook" created').should('be.visible')
  })

  it('shows Last Changes tab on Playbook view with collapsing and task filter', () => {
    cy.contains('Playbooks').click()
    cy.get('table tbody tr').first().find('a').first().click()
    cy.contains('button', 'Last Changes').click()
    cy.contains('Last task changes').should('be.visible')
    cy.contains('more [1]').should('be.visible').click()
    cy.contains('show less').should('be.visible').click()

    cy.get('input[aria-label="Filter by task name"]').type('firewall')
    cy.contains('button', 'Filter').click()
    cy.contains('Configure firewall').should('be.visible')
    cy.contains('Install nginx').should('not.exist')
    cy.contains('button', 'Clear').click()
    cy.contains('Install nginx').should('be.visible')
  })

  it('shows Last Changes tab on Host view', () => {
    cy.contains('Hosts').click()
    cy.get('table tbody tr').first().find('a').first().click()
    cy.contains('button', 'Last Changes').click()
    cy.contains('Last task changes').should('be.visible')
    cy.contains('Install nginx').should('be.visible')
  })
})
