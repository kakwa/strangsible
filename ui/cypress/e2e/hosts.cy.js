// Hosts list: only the selected project's hosts are shown; the project and
// playbook selectors drive the scoped hosts endpoint. Host names are links to
// the host detail page and the Actions column queues a run per host.
const isoAgo = (ms) => new Date(Date.now() - ms).toISOString()

describe('Hosts', () => {
  beforeEach(() => {
    cy.login()
    cy.visit('/hosts')
    cy.get('h4').contains('Hosts').should('be.visible')
    cy.contains('td', 'web-01')
  })

  const selectCollection = (name) =>
    cy.get('nav select[aria-label="Project"]').select(name)

  it('lists the hosts of the default project with their details', () => {
    for (const name of ['web-01', 'web-02']) {
      cy.contains('td', name)
    }
    cy.contains('td', 'db-01').should('not.exist')
    cy.get('table tbody tr').should('have.length', 2)
    cy.location('search').should('contain', 'playbook=web')

    cy.contains('td', 'web-01')
      .closest('tr')
      .then((row) => {
        expect(row.text()).to.contain('10.0.1.10')
        expect(row.find('.mantine-Badge-root').text()).to.contain('webservers')
        expect(row.find('.mantine-Badge-root').text()).to.contain('changed')
      })
  })

  it('filters hosts by selected playbook', () => {
    cy.get('select[aria-label="Playbook"]').should('have.value', 'web')
    cy.get('table tbody tr').should('have.length', 2)

    cy.get('select[aria-label="Playbook"]').select('common')
    cy.contains('td', 'web-01')
    cy.contains('td', 'web-02').should('not.exist')
    cy.get('table tbody tr').should('have.length', 1)
    cy.location('search').should('contain', 'playbook=common')
  })

  it('restores the selected playbook from the querystring', () => {
    cy.visit('/hosts?project=alpha&playbook=common')
    cy.get('select[aria-label="Playbook"]').should('have.value', 'common')
    cy.contains('td', 'web-01')
    cy.contains('td', 'web-02').should('not.exist')
    cy.get('table tbody tr').should('have.length', 1)
  })

  it('filters hosts by name', () => {
    const search = 'input[placeholder="Search hosts by name"]'
    cy.get(search).type('web-')
    cy.get('table tbody tr').should('have.length', 2)

    cy.get(search).clear().type('DB-01')
    cy.location('search').should('contain', 'match=DB-01')
    cy.get('table tbody tr').should('have.length', 1)
    cy.get('table tbody tr').should('contain.text', 'No hosts matching')

    cy.get(search).clear()
    cy.location('search').should('not.contain', 'match=')
    cy.get('table tbody tr').should('have.length', 2)
  })

  it('switches projects and filters hosts by playbook', () => {
    selectCollection('beta')

    // The first playbook only ran on db-01.
    cy.contains('td', 'db-01')
    cy.contains('td', 'adhoc-01').should('not.exist')
    cy.get('table tbody tr').should('have.length', 1)
    cy.location('search').should('contain', 'playbook=databases')

    // bootstrap also ran on adhoc-01.
    cy.get('select[aria-label="Playbook"]').select('bootstrap')
    cy.contains('td', 'db-01')
    cy.contains('td', 'adhoc-01')
    cy.contains('td', 'web-01').should('not.exist')
    cy.get('table tbody tr').should('have.length', 2)
    cy.location('search')
      .should('contain', 'project=beta')
      .and('contain', 'project=beta')
      .and('contain', 'playbook=bootstrap')
  })

  it('loads more hosts while scrolling and sends the filter to the API', () => {
    const all = Array.from({ length: 60 }, (_, i) => ({
      name: `node-${String(i).padStart(2, '0')}`,
      ip: `10.2.0.${i + 1}`,
      groups: [],
      last_status: 'ok',
      last_run: {
        run_id: 1,
        playbook: 'web',
        started_at: isoAgo(30 * 60_000),
        status: 'ok',
      },
      last_runs: {
        web: {
          run_id: 1,
          playbook: 'web',
          started_at: isoAgo(30 * 60_000),
          status: 'ok',
        },
      },
    }))
    cy.intercept('GET', '/api/v1/projects/alpha/hosts*', (req) => {
      req.alias = req.query.cursor
        ? 'cursorHostPages'
        : req.query.match
          ? 'matchedHostPages'
          : 'hostPages'
      const limit = Math.min(Number(req.query.limit) || 50, 20)
      const match = String(req.query.match || '').toLowerCase()
      const list = match
        ? all.filter((h) => h.name.toLowerCase().includes(match))
        : all
      const offset = Number(req.query.cursor) || 0
      const data = list.slice(offset, offset + limit)
      const nextOffset =
        offset + data.length < list.length ? offset + data.length : null
      const next = new URL(req.url)
      if (nextOffset === null) next.searchParams.delete('cursor')
      else next.searchParams.set('cursor', String(nextOffset))
      req.reply({
        statusCode: 200,
        body: {
          data,
          _links: {
            limit,
            has_more: nextOffset !== null,
            self: req.url,
            first: '',
            next: nextOffset === null ? '' : next.toString(),
            prev: '',
            next_qs: {},
            prev_qs: {},
          },
        },
      })
    }).as('hostPages')
    // Playbook membership now arrives with each host; no per-host probes.
    cy.intercept('GET', '**/playbooks/web/hosts/*/runs?limit=1').as(
      'hostRunProbes',
    )

    cy.visit('/hosts?project=alpha&playbook=web')
    cy.wait('@hostPages')
    cy.contains('td', 'node-00')
    cy.contains('td', 'node-19')
    cy.contains('td', 'node-20').should('not.exist')

    cy.get('.mantine-AppShell-main').scrollTo('bottom')
    cy.wait('@cursorHostPages')
    cy.contains('td', 'node-20')

    cy.get('input[aria-label="Search hosts by name"]').type('NODE-5')
    cy.location('search').should('contain', 'match=NODE-5')
    cy.wait('@matchedHostPages')
      .its('request.query.match')
      .should('eq', 'NODE-5')
    cy.contains('td', 'node-50')
    cy.contains('td', 'node-00').should('not.exist')
    cy.get('@hostRunProbes.all').should('have.length', 0)
  })

  it('opens a host from its row', () => {
    cy.contains('td', 'web-02').click()
    cy.location('pathname').should('eq', '/hosts/web-02')
    cy.location('search')
      .should('contain', 'project=alpha')
      .and('contain', 'playbook=web')
  })

  it('links host names to the host detail page', () => {
    cy.contains('a', 'web-01')
      .should('have.attr', 'href', '/hosts/web-01?project=alpha&playbook=web')
      .click()
    cy.location('pathname').should('eq', '/hosts/web-01')
    cy.location('search')
      .should('contain', 'project=alpha')
      .and('contain', 'playbook=web')
  })

  it('queues a run for one host from the Actions column', () => {
    cy.intercept(
      'POST',
      '/api/v1/projects/alpha/playbooks/web/hosts/web-02/runs',
    ).as('runHost')
    cy.contains('tr', 'web-02')
      .contains('button', 'Run')
      .should('be.visible')
      .click()
    cy.wait('@runHost').then(({ response }) => {
      expect(response.statusCode).to.eq(202)
      expect(response.body.status).to.eq('queued')
      expect(response.body.limit).to.eq('web-02')
    })
    // The row click must not fire: the page stays on the hosts list.
    cy.location('pathname').should('eq', '/hosts')
  })
})
