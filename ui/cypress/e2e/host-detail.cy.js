// Host detail: a playbook selector drives the playbook/host-scoped runs URL,
// runs and Ansible facts are split into tabs, new runs can be triggered on the
// host, and each run links to its task detail screen.
describe('Host detail', () => {
  beforeEach(() => {
    cy.login()
  })

  it('renders runs for the selected playbook and the host facts', () => {
    cy.intercept(
      'GET',
      '/api/v1/projects/alpha/playbooks/web/hosts/web-01/runs?limit=10',
    ).as('webRuns')
    cy.visit('/hosts/web-01?project=alpha')
    cy.wait('@webRuns')

    cy.get('h4').contains('web-01').should('be.visible')
    cy.contains('p', '← back to hosts')

    cy.contains('[role="tab"]', 'Playbook Runs').should('be.visible')
    cy.contains('[role="tab"]', 'Ansible Facts').should('be.visible')
    cy.get('table')
      .contains('a', '#3')
      .should(
        'have.attr',
        'href',
        '/runs/3?project=alpha&playbook=web&host=web-01',
      )
    cy.get('table').contains('td', 'changed')

    cy.contains('[role="tab"]', 'Ansible Facts').click()
    cy.get('.code-view')
      .should('contain.text', '"ansible_hostname": "web-01"')
      .and('contain.text', '"address": "10.0.1.10"')
    // Facts are rendered as pretty JSON with real source line numbers.
    const gutter = '.code-view [data-sh-code-line-number]'
    cy.get(gutter).should('have.length', 7)
    cy.get(gutter).first().should('contain.text', '1')
    cy.get(gutter).last().should('contain.text', '7')

    cy.contains('[role="tab"]', 'Playbook Runs').click()
    cy.contains('h4', 'Task changes').should('not.exist')
  })

  // Run IDs are nanosecond uint64s: JSON.parse would round this one to
  // 1795986394852385500 and build a link to a run that does not exist.
  it('keeps large run IDs exact in links', () => {
    cy.intercept(
      'GET',
      '/api/v1/projects/alpha/playbooks/web/hosts/web-01/runs?limit=10',
      {
        statusCode: 200,
        headers: { 'content-type': 'application/json' },
        body:
          '{"data":[{"run_id":1795986394852385654,"host":"web-01",' +
          '"playbook":"web","started_at":"2026-11-29T23:27:56Z",' +
          '"status":"ok","ok":1}],"_links":{}}',
      },
    ).as('bigIDRuns')
    cy.visit('/hosts/web-01?project=alpha&playbook=web')
    cy.wait('@bigIDRuns')

    cy.get('table')
      .contains('a', '#17959863')
      .should('have.attr', 'title', 'Run #1795986394852385654')
      .and(
        'have.attr',
        'href',
        '/runs/1795986394852385654?project=alpha&playbook=web&host=web-01',
      )
    cy.get('table')
      .find('a[href*="/runs/1795986394852385500"]')
      .should('not.exist')
  })

  it('triggers a run restricted to this host', () => {
    cy.intercept(
      'POST',
      '/api/v1/projects/alpha/playbooks/web/hosts/web-01/runs',
    ).as('triggerHostRun')
    cy.visit('/hosts/web-01?project=alpha')

    cy.contains('button', 'Run on this host').click()
    cy.wait('@triggerHostRun').then(({ request, response }) => {
      expect(request.body.comment || '').to.eq('')
      expect(response.statusCode).to.eq(202)
      expect(response.body.limit).to.eq('web-01')
      cy.contains('Run queued')
        .closest('.mantine-Alert-root')
        .should('contain.text', `Run #${response.body.run_id} queued on web-01`)
      cy.contains('a', `#${response.body.run_id}`).should(
        'have.attr',
        'href',
        `/runs/${response.body.run_id}?project=alpha&playbook=web&host=web-01`,
      )
    })
  })

  it('shows runs for the playbook selected in the URL', () => {
    cy.intercept(
      'GET',
      '/api/v1/projects/alpha/playbooks/common/hosts/web-01/runs*',
    ).as('commonRuns')
    cy.visit('/hosts/web-01?project=alpha&playbook=common')
    cy.wait('@commonRuns')
    cy.contains('td', '#1')
    cy.contains('td', '#3').should('not.exist')
  })

  it('auto-selects the first playbook with runs for the host', () => {
    cy.intercept(
      'GET',
      '/api/v1/projects/beta/playbooks/bootstrap/hosts/adhoc-01/runs?limit=10',
    ).as('bootstrapRuns')
    cy.visit('/hosts/adhoc-01?project=beta')
    cy.wait('@bootstrapRuns')

    cy.get('table').contains('td', '#5')
    cy.get('table').contains('td', 'changed')
  })

  it('navigates back to the hosts list with the scope preserved', () => {
    cy.visit('/hosts/web-01?project=alpha')
    cy.contains('p', '← back to hosts').click()
    cy.location('pathname').should('eq', '/hosts')
    cy.location('search').should('contain', 'project=alpha')
  })
})
