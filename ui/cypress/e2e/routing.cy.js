// Routing fallbacks: unknown paths land on the dashboard, unknown hosts get
// a dedicated "not found" state, and run details are reachable from a scoped URL.
describe('Routing', () => {
  beforeEach(() => {
    cy.login()
  })

  it('redirects unknown paths to the dashboard', () => {
    cy.visit('/definitely-not-a-route')
    cy.location('pathname').should('eq', '/')
    cy.contains('h4', 'Projects').should('be.visible')
  })

  it('shows "host not found" for an unknown host', () => {
    cy.visit('/hosts/ghost-01?project=alpha')
    cy.contains('Host not found')
    cy.contains('It may have been removed from the inventory.')
  })

  it('renders a scoped run detail route', () => {
    cy.intercept('GET', '/api/v1/projects/alpha/playbooks/web/runs/42').as(
      'runDetail',
    )
    cy.visit('/runs/42?project=alpha&playbook=web')
    cy.wait('@runDetail')
    cy.location('pathname').should('eq', '/runs/42')
    cy.contains('h4', 'Run #42').should('be.visible')
    cy.contains('h5', 'Tasks').should('be.visible')
  })

  it('returns to the parent list when switching projects from a detail view', () => {
    // From a playbook detail page -> /playbooks
    cy.visit('/playbooks/web?project=alpha')
    cy.get('main').contains('h4', 'web').should('be.visible')
    cy.get('nav select[aria-label="Project"]').select('beta')
    cy.location('pathname').should('eq', '/playbooks')
    cy.location('search').should('contain', 'project=beta')
    cy.contains('td', 'databases').should('be.visible')
    cy.contains('Could not load the run history').should('not.exist')

    // From a host detail page -> /hosts
    cy.visit('/hosts/web-01?project=alpha')
    cy.get('h4').contains('web-01').should('be.visible')
    cy.get('nav select[aria-label="Project"]').select('beta')
    cy.location('pathname').should('eq', '/hosts')
    cy.location('search').should('contain', 'project=beta')
    cy.contains('td', 'db-01').should('be.visible')
    cy.contains('Host not found').should('not.exist')

    // From a playbook run detail page -> /playbooks
    cy.visit('/runs/42?project=alpha&playbook=web')
    cy.get('main').contains('h4', 'Run #42').should('be.visible')
    cy.get('nav select[aria-label="Project"]').select('beta')
    cy.location('pathname').should('eq', '/playbooks')
    cy.location('search').should('contain', 'project=beta')

    // From a host-scoped run detail page -> /hosts
    cy.visit('/runs/3?project=alpha&playbook=web&host=web-01')
    cy.get('main').contains('h4', 'Run #3').should('be.visible')
    cy.get('nav select[aria-label="Project"]').select('beta')
    cy.location('pathname').should('eq', '/hosts')
    cy.location('search').should('contain', 'project=beta')
  })

  it('does not serve removed or flattened API endpoints', () => {
    for (const path of [
      '/api/runs',
      '/api/v1/workers',
      '/api/v1/hosts/web-01/changes',
    ]) {
      cy.request({ url: path, failOnStatusCode: false })
        .its('status')
        .should('eq', 404)
    }
  })
})
