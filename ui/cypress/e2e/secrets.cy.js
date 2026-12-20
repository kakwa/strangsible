// Secrets are project-scoped and value-blind: the API stores values but
// never returns them, so the UI only manages identities. The list, create
// and delete flows all hang off /api/v1/projects/{p}/secrets.
describe('Secrets', () => {
  beforeEach(() => {
    cy.login()
    cy.request('POST', '/api/v1/_mock/reset-secrets')
    cy.intercept('GET', '/api/v1/projects/alpha/secrets').as('alphaSecrets')
    cy.intercept('GET', '/api/v1/projects/beta/secrets').as('betaSecrets')
    cy.visit('/secrets?project=alpha')
    cy.wait('@alphaSecrets')
    cy.contains('Stored secrets').should('be.visible')
  })

  it('lists the project secrets', () => {
    cy.contains('td', 'db_creds').should('be.visible')
    cy.contains('td', 'api_token').should('be.visible')
    cy.contains('No secrets stored for this project.').should('not.exist')
  })

  it('shows the empty state for a project without secrets', () => {
    cy.visit('/secrets?project=beta')
    cy.wait('@betaSecrets')
    cy.contains('No secrets stored for this project.')
    cy.contains('td', 'db_creds').should('not.exist')
  })

  it('stores a new secret without echoing the value back', () => {
    cy.intercept('POST', '/api/v1/projects/alpha/secrets').as('createSecret')
    cy.get('input[aria-label="Secret name"]').type('webhook')
    cy.get('input[aria-label="Secret value"]').type('s3cr3t')
    cy.contains('button', 'Store').click()
    cy.wait('@createSecret')
      .its('request.body')
      .should('deep.equal', { name: 'webhook', values: ['s3cr3t'] })

    cy.contains('Secret webhook stored')
    cy.contains('The API never returns secret values')
    cy.wait('@alphaSecrets') // list refresh after the create
    cy.contains('td', 'webhook')
    cy.get('input[aria-label="Secret name"]').should('have.value', '')
  })

  it('rejects a duplicate secret name', () => {
    cy.get('input[aria-label="Secret name"]').type('db_creds')
    cy.get('input[aria-label="Secret value"]').type('whatever')
    cy.contains('button', 'Store').click()
    cy.contains('Request failed')
    cy.contains('secret name already exists')
  })

  it('deletes a secret', () => {
    cy.intercept('DELETE', '/api/v1/projects/alpha/secrets/api_token').as(
      'deleteSecret',
    )
    cy.contains('td', 'api_token')
      .closest('tr')
      .contains('button', 'Delete')
      .click()
    cy.wait('@deleteSecret')
    cy.wait('@alphaSecrets') // list refresh after the delete
    cy.contains('td', 'db_creds').should('be.visible')
    cy.contains('td', 'api_token').should('not.exist')
  })

  it('surfaces a load failure when the secrets list cannot be fetched', () => {
    // Registered last, so it takes precedence over the beforeEach list stub.
    cy.intercept('GET', '/api/v1/projects/alpha/secrets', {
      statusCode: 500,
      body: { error: 'boom' },
    }).as('secretsFail')
    cy.visit('/secrets?project=alpha')
    cy.wait('@secretsFail')
    cy.contains('API unavailable').should('be.visible')
    cy.contains('HTTP 500')
  })
})
