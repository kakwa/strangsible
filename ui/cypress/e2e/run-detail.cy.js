// Run detail: the last-run links open a scoped screen with aggregate metadata
// and every per-task result of that run. Skipped tasks are hidden by default,
// other statuses can be filtered inclusion-style, and rows expand in place to
// show their captured diff/error. Assertions are scoped to <main> because the
// sidebar repeats the run number as the section title.
describe('Run detail', () => {
  beforeEach(() => {
    cy.login()
  })

  it('shows run metadata, filters statuses and expands a task diff', () => {
    cy.intercept('GET', '/api/v1/projects/alpha/playbooks/web/runs/42').as(
      'runDetail',
    )
    cy.visit('/runs/42?project=alpha&playbook=web')
    cy.wait('@runDetail')

    cy.get('main').contains('h4', 'Run #42').should('be.visible')
    cy.get('main')
      .contains('h4', 'Run #42')
      .closest('.mantine-Card-root')
      .should('contain.text', 'ok')
      .and('contain.text', 'web')
      .and('contain.text', 'Started:')
      .and('contain.text', 'Duration:')

    // Four tasks are loaded; skipped is excluded until it is selected.
    cy.get('main').contains('3 of 4 shown').should('be.visible')
    cy.get('main table').should('not.contain.text', 'Reload nginx')
    cy.get('main').contains('button', 'skipped (1)').click()
    cy.get('main').contains('1 of 4 shown').should('be.visible')
    cy.get('main table').should('contain.text', 'Reload nginx')

    cy.get('main').contains('button', 'All (4)').click()
    cy.get('main').contains('4 shown').should('be.visible')
    cy.get('main').contains('button', 'changed (1)').click()
    cy.get('main').contains('1 of 4 shown').should('be.visible')
    cy.get('main table')
      .should('contain.text', 'web-01')
      .and('not.contain.text', 'web-02')

    cy.get('main').contains('button', 'All (4)').click()
    cy.get('main table').contains('td', 'Install nginx').should('be.visible')
    cy.get('main table')
      .contains('tr', 'Install nginx')
      .contains('button', 'Show')
      .click()
    cy.get('main table')
      .should('contain.text', 'Diff')
      .and('contain.text', '+present')

    // Added and removed diff rows carry distinct, visible tints.
    // Regression guard: a CSS minifier once rewrote the light-dark()
    // tints into an invalid var() fallback pair and dropped both
    // backgrounds, leaving added and removed rows looking identical.
    // The unannotated diff-meta row supplies the untinted reference.
    cy.get('.code-view').then(($root) => {
      const bg = (s) =>
        window.getComputedStyle($root[0].querySelector(s)).backgroundColor
      const meta = bg('.sh__line--diff-meta')
      expect(bg('.sh__line--diff-add')).to.not.equal(meta)
      expect(bg('.sh__line--diff-remove')).to.not.equal(meta)
    })
    cy.get('main table').contains('button', 'Hide').should('be.visible')
    cy.contains('p', '← back to playbooks')
  })

  it('loads every task without a load more control', () => {
    cy.intercept('GET', '/api/v1/projects/alpha/playbooks/common/runs/41').as(
      'run41',
    )
    cy.visit('/runs/41?project=alpha&playbook=common')
    cy.wait('@run41')

    cy.get('main').contains('205 shown').should('be.visible')
    cy.get('main table tbody tr').should('have.length', 205)
    cy.get('main table')
      .contains('td', 'Check service 204')
      .should('be.visible')
    cy.contains('button', 'Load more tasks').should('not.exist')
  })

  it('shows the run error summary and opens the raw logs in a modal', () => {
    cy.intercept('GET', '/api/v1/projects/alpha/playbooks/common/runs/41').as(
      'run41',
    )
    cy.visit('/runs/41?project=alpha&playbook=common')
    cy.wait('@run41')

    // The alert carries the diagnosis only; the appended Ansible output is
    // kept out of the page and opened by clicking the whole alert.
    cy.get('main')
      .contains('.mantine-Alert-root', 'Run error')
      .should('contain.text', 'ssh connection failure')
      .and('not.contain.text', 'PLAY RECAP')

    cy.get('main').contains('.mantine-Alert-root', 'Run error').click()
    cy.get('[role="dialog"]')
      .should('be.visible')
      .and('contain.text', 'Run error — raw logs')
      .and('contain.text', 'PLAY RECAP')
      .and('contain.text', 'ssh: handshake failed')

    cy.get('[role="dialog"]')
      .find('button[aria-label="Close raw logs"]')
      .click()
    cy.get('[role="dialog"]').should('not.exist')
  })

  it('shows only the requested host on a host-scoped run', () => {
    cy.intercept(
      'GET',
      '/api/v1/projects/alpha/playbooks/web/hosts/web-01/runs/3',
    ).as('hostWeb01Run')
    cy.visit('/runs/3?project=alpha&playbook=web&host=web-01')
    cy.wait('@hostWeb01Run')

    cy.get('main table')
      .should('contain.text', 'web-01')
      .and('not.contain.text', 'web-02')
  })

  it('shows a failed host-scoped run with its task error', () => {
    cy.intercept(
      'GET',
      '/api/v1/projects/beta/playbooks/databases/hosts/db-01/runs/4',
    ).as('hostRun')
    cy.visit('/runs/4?project=beta&playbook=databases&host=db-01')
    cy.wait('@hostRun')

    cy.get('main')
      .contains('h4', 'Run #4')
      .closest('.mantine-Card-root')
      .should('contain.text', 'failed')
      .and('contain.text', 'db-01')
    cy.get('main table').contains('td', 'Start PostgreSQL').should('be.visible')
    cy.get('main table')
      .contains('tr', 'Start PostgreSQL')
      .contains('button', 'Show')
      .click()
    cy.get('main table')
      .should('contain.text', 'Error')
      .and('contain.text', 'database unreachable')
    cy.contains('p', '← back to host')
  })

  it('reports an unknown run', () => {
    cy.visit('/runs/999999?project=alpha&playbook=web')
    cy.get('main').contains('Could not load run').should('be.visible')
    cy.get('main').contains('Run not found').should('be.visible')
  })
})
