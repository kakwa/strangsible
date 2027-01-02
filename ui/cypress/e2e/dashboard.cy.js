// Dashboard: counts are derived from orgs, project details, hosts and
// playbooks. There is no stats endpoint and no recent-runs table anymore.
describe('Dashboard', () => {
  beforeEach(() => {
    cy.login()
    cy.visit('/')
    cy.get('h4').contains('Dashboard').should('be.visible')
    cy.contains('h4', 'Projects').should('be.visible')
  })

  it('renders overview cards from project data', () => {
    // 2 alpha hosts + 2 beta hosts.
    cy.contains('p', 'Hosts').parent().contains('4')
    cy.contains('across 2 projects')

    // 2 alpha playbooks + 2 beta playbooks, 1 failed -> 3 healthy.
    cy.contains('p', 'Playbooks').parent().contains('4')
    cy.contains('3 healthy')

    // Two projects under default and lab.
    cy.contains('p', 'Projects').parent().contains('2')
    cy.contains('configured')

    // The failed-status count comes from the playbooks lists.
    cy.contains('p', 'Failed playbooks').parent().contains('1')
    cy.contains('last run')
  })

  it('lists each project with host and playbook counts', () => {
    const alpha = () => cy.contains('td', 'alpha').closest('tr')
    const beta = () => cy.contains('td', 'beta').closest('tr')
    alpha().should('contain.text', '2').and('contain.text', 'web, common')
    beta()
      .should('contain.text', '2')
      .and('contain.text', 'databases, bootstrap')

    cy.contains('h4', 'Recent runs').should('not.exist')
    cy.get('table tbody tr').should('have.length', 2)
  })

  it('navigates through the sidebar sections', () => {
    cy.get('[aria-label="Toggle sidebar"]').should(($el) => {
      const style = $el[0].ownerDocument.defaultView.getComputedStyle($el[0])
      expect(style.borderTopStyle).to.equal('solid')
      expect(style.borderTopWidth).to.not.equal('0px')
    })
    cy.get('[aria-label="Dashboard"]').click()
    cy.location('pathname').should('eq', '/')
    cy.get('[aria-label="Hosts"]').click()
    cy.location('pathname').should('eq', '/hosts')
    cy.get('[aria-label="Playbooks"]').click()
    cy.location('pathname').should('eq', '/playbooks')
    cy.get('[aria-label="SSH keys"]').click()
    cy.location('pathname').should('eq', '/ssh/keys')
    cy.get('[aria-label="Host keys"]').click()
    cy.location('pathname').should('eq', '/ssh/host-keys')
    cy.get('[aria-label="Dashboard"]').click()
    cy.location('pathname').should('eq', '/')
  })
})
