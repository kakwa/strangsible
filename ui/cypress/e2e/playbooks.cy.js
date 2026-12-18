// Playbooks view: metadata comes from the selected project's playbooks
// endpoint. Playbook names link to the playbook's run history page, the
// Hosts button links to the filtered hosts list, and clicking a configured
// path loads that file into a code block.
describe('Playbooks', () => {
  beforeEach(() => {
    cy.login()
    cy.visit('/playbooks?project=alpha')
    cy.contains('h4', 'Playbooks').should('be.visible')
  })

  const selectCollection = (name) =>
    cy.get('nav select[aria-label="Project"]').select(name)

  it('lists playbooks with path, inventory, host counts and last run', () => {
    cy.contains('td', 'web')
      .closest('tr')
      .should('contain.text', 'playbooks/web.yml')
      .and('contain.text', 'inventory/hosts')
      .and('contain.text', '2 / 2 Hosts OK')
      .and('contain.text', 'ago')

    cy.contains('td', 'common')
      .closest('tr')
      .should('contain.text', 'playbooks/common.yml')
      .and('contain.text', 'inventory/hosts')
      .and('contain.text', '4 / 5 Hosts')
      .and('contain.text', 'ago')
  })

  it('colors host counts by success rate', () => {
    const badge = (title) => cy.get(`[title="${title}"]`)
    const color = (title, expected) =>
      badge(title).should(($el) =>
        expect($el.attr('style')).to.contain(expected),
      )

    // All hosts ok, 80% ok and below 80% ok.
    badge('2 of 2 hosts OK').should('contain.text', '2 / 2 Hosts OK')
    color('2 of 2 hosts OK', 'green')
    badge('4 of 5 hosts OK').should('contain.text', '4 / 5 Hosts')
    color('4 of 5 hosts OK', 'orange')

    selectCollection('beta')
    badge('0 of 1 hosts OK').should('contain.text', '0 / 1 Host')
    color('0 of 1 hosts OK', 'red')
  })

  it('links playbook names to the playbook runs page', () => {
    cy.contains('a', 'web')
      .should('have.attr', 'href', '/playbooks/web?project=alpha')
      .click()

    cy.location('pathname').should('eq', '/playbooks/web')
    cy.location('search').should('contain', 'project=alpha')
    cy.get('main').contains('h4', 'web').should('be.visible')
    cy.get('main').contains('h4', 'Runs').should('be.visible')
    cy.get('main')
      .contains('a', '#42')
      .should('have.attr', 'href', '/runs/42?project=alpha&playbook=web')
    // The back link returns to the playbooks list.
    cy.get('main').contains('p', '← back to playbooks').should('be.visible')
    cy.get('main').contains('button', 'Run Playbook').should('be.visible')
  })

  it('links the hosts button to the filtered hosts page', () => {
    cy.contains('td', 'web')
      .closest('tr')
      .contains('a', 'Hosts')
      .should('have.attr', 'href', '/hosts?project=alpha&playbook=web')
      .click()

    cy.location('pathname').should('eq', '/hosts')
    cy.location('search').should('contain', 'playbook=web')
    cy.contains('td', 'web-01')
  })

  it('triggers a playbook run and links to the run details', () => {
    cy.intercept('POST', '/api/v1/projects/alpha/playbooks/web/runs').as(
      'triggerWeb',
    )

    cy.contains('a', '#42').should(
      'have.attr',
      'href',
      '/runs/42?project=alpha&playbook=web',
    )
    cy.contains('td', 'web').closest('tr').contains('button', 'Run').click()

    cy.wait('@triggerWeb').then(({ request, response }) => {
      expect(request.body.comment || '').to.eq('')
      expect(response.statusCode).to.eq(202)
      cy.contains('Run queued')
        .closest('.mantine-Alert-root')
        .should('contain.text', `Run #${response.body.run_id} queued for web`)
      cy.contains('a', `#${response.body.run_id}`).should(
        'have.attr',
        'href',
        `/runs/${response.body.run_id}?project=alpha&playbook=web`,
      )
    })
  })

  it('shows the clicked playbook file in a code block', () => {
    cy.intercept(
      'GET',
      '/api/v1/projects/alpha/playbooks/web/files/playbook',
    ).as('playbookFile')

    cy.contains('button', 'playbooks/web.yml').click()
    cy.wait('@playbookFile')

    cy.contains('h5', 'playbooks/web.yml').should('be.visible')
    cy.get('.code-view').should('contain.text', 'name: Install nginx')
    // A trailing newline must not produce an extra, empty numbered line:
    // the Code component numbers each rendered row via a
    // [data-sh-code-line-number] span.
    const gutter = '.code-view [data-sh-code-line-number]'
    cy.get(gutter).should('have.length', 8)
    cy.get(gutter).first().should('contain.text', '1')
    cy.get(gutter).last().should('contain.text', '8')
    cy.contains('h4', 'Recent playbook runs').should('not.exist')
  })

  it('shows the clicked inventory file in a code block', () => {
    cy.intercept(
      'GET',
      '/api/v1/projects/alpha/playbooks/web/files/inventory',
    ).as('inventoryFile')

    cy.contains('button', 'inventory/hosts').click()
    cy.wait('@inventoryFile')

    cy.contains('h5', 'inventory/hosts').should('be.visible')
    cy.get('.code-view')
      .should('contain.text', '[webservers]')
      .and('contain.text', 'web-02 ansible_host=10.0.1.11')
    cy.get('.code-view [data-sh-code-line-number]').should(
      'have.length.at.least',
      3,
    )
  })

  it('loads more playbooks while scrolling and filters them on the server', () => {
    const all = Array.from({ length: 60 }, (_, i) => {
      const name = `pb-${String(i).padStart(2, '0')}`
      return {
        name,
        playbook: `playbooks/${name}.yml`,
        inventory: 'inventory/hosts',
      }
    })
    cy.intercept('GET', '/api/v1/projects/alpha/playbooks*', (req) => {
      req.alias = req.query.cursor
        ? 'cursorPlaybookPages'
        : req.query.match
          ? 'matchedPlaybookPages'
          : 'playbookPages'
      // Force several pages even though the UI asks for 50 rows at a time.
      const limit = Math.min(Number(req.query.limit) || 50, 20)
      const match = String(req.query.match || '').toLowerCase()
      const list = match
        ? all.filter((pb) => pb.name.toLowerCase().includes(match))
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
    }).as('playbookPages')

    cy.visit('/playbooks?project=alpha')
    cy.wait('@playbookPages')
    cy.contains('td', 'pb-00')
    cy.contains('td', 'pb-19')
    cy.contains('td', 'pb-20').should('not.exist')

    cy.get('.mantine-AppShell-main').scrollTo('bottom')
    cy.wait('@cursorPlaybookPages')
    cy.contains('td', 'pb-20')
    cy.contains('td', 'pb-39')

    cy.get('input[aria-label="Search playbooks by name"]').type('PB-5')
    cy.location('search').should('contain', 'match=PB-5')
    cy.wait('@matchedPlaybookPages')
      .its('request.query.match')
      .should('eq', 'PB-5')
    cy.contains('td', 'pb-50')
    cy.contains('td', 'pb-00').should('not.exist')
  })

  it('switches to another project and shows its playbooks', () => {
    selectCollection('beta')

    cy.contains('td', 'databases')
      .closest('tr')
      .should('contain.text', '0 / 1 Host')
      .and('contain.text', 'ago')
    cy.contains('td', 'bootstrap')
      .closest('tr')
      .should('contain.text', 'never run')
    cy.contains('td', 'web').should('not.exist')
  })
})
