// API token self-service is global: list/create/revoke all use
// /api/v1/tokens, and one token works against every project. The raw value
// of a new token is shown exactly once in a copyable alert.
describe('Tokens', () => {
  beforeEach(() => {
    cy.login()
    cy.request('POST', '/api/v1/_mock/reset-tokens')
    cy.intercept('GET', '/api/v1/tokens').as('tokens')
    cy.visit('/tokens')
    cy.wait('@tokens')
    cy.contains('Your API tokens').should('be.visible')
  })

  it('shows the empty state with no tokens', () => {
    cy.contains('No tokens yet — create one above.')
  })

  it('creates a token, shows the raw value once, and revokes', () => {
    cy.intercept('POST', '/api/v1/tokens').as('createToken')
    cy.get('input[placeholder="e.g. ci, laptop"]').type('ci')
    cy.contains('button', 'Create token').click()
    cy.wait('@createToken')
      .its('request.body')
      .should('deep.equal', { name: 'ci', ttl_hours: 0 })

    cy.contains('Token ci created')
    cy.get('code')
      .last()
      .should(($code) => {
        expect($code.text()).to.match(/^ust_[0-9a-f]{64}$/)
      })

    cy.contains('td', 'ci')
      .closest('tr')
      .should('contain.text', 'ust_')
      .and('contain.text', 'never used')

    cy.intercept('DELETE', '/api/v1/tokens/ci').as('deleteToken')
    cy.contains('td', 'ci').closest('tr').contains('button', 'Revoke').click()
    cy.wait('@deleteToken')
    cy.contains('No tokens yet — create one above.')
  })

  it('rejects a duplicate token name for the same owner', () => {
    cy.get('input[placeholder="e.g. ci, laptop"]').type('dup')
    cy.contains('button', 'Create token').click()
    cy.contains('Token dup created')

    cy.get('input[placeholder="e.g. ci, laptop"]').type('dup')
    cy.contains('button', 'Create token').click()
    cy.contains('Token request failed')
    cy.contains('token "dup" already exists')
  })

  it('generates a 12h token and shows the env snippet in a modal', () => {
    cy.intercept('POST', '/api/v1/tokens').as('generateToken')
    cy.contains('button', 'Generate env snippet (12h)').click()
    cy.wait('@generateToken')
      .its('request.body')
      .should((body) => {
        expect(body.name).to.match(/^cli-\d{8}-\d{6}$/)
        expect(body.ttl_hours).to.equal(12)
      })

    cy.contains('.mantine-Modal-content', 'generated').within(() => {
      cy.get('pre')
        .should('contain.text', 'export STRANGSIBLE_URL=')
        .and('contain.text', 'export STRANGSIBLE_TOKEN=')
      cy.contains('button', 'Copy to clipboard').should('be.visible')
      cy.contains('button', 'Close').click({ force: true })
    })
    cy.contains('.mantine-Modal-content', 'generated').should('not.exist')
  })
})
