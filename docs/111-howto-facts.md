---
id: howto-facts
title: 'Leverage playbook facts'
---

# Leverage playbook facts

Strangsible stores the facts each host reports during a run and can hand the
stored facts of other hosts to subsequent runs, so playbooks build on what
earlier runs learned — hardware sizes, service lists, custom inventories —
without querying hosts again. This guide covers how facts are stored, how
to share them across runs with `external_facts`, and two worked examples:
weighted load balancing from gathered core counts, and a custom fact set on
one host and consumed from another.

## 1. How facts are stored

- Any task result that carries an `ansible_facts` dict is captured: the
  implicit Gathering Facts task, `set_fact`, and modules that return facts.
  Facts reported by several tasks for the same host in one run are merged.
- Strangsible keeps the latest snapshot per host. A run that returns no facts
  leaves the previous snapshot in place.
- Facts follow the host identity — project, host name, playbook and
  inventory — so the same hostname seen by different playbooks keeps
  separate records. Injection (section 2) uses the latest snapshot per host
  name within the project.
- View them in the UI under the host's _Ansible Facts_ tab, or in the host
  records returned by `GET /api/v1/projects/{project}/hosts`. Secret values
  inside facts are masked like other output.

## 2. Share facts across runs: `external_facts`

A playbook opts in to reading stored facts with the per-playbook
`external_facts` option in `.strangsible.yml` (see the
[.strangsible.yml reference](./204-reference-strangsible-yml.md)):

```yaml
playbooks:
  - name: distribute
    playbook: distribute.yml
    inventory: inventory/web.yml
    external_facts: true
```

When it is on, the worker collects the stored facts of every host of the
run's project at run start and injects them as a single `external_fact`
variable — a dict keyed by host name — through extra vars:

```yaml
external_fact:
  web1:
    ansible_processor_vcpus: 8
  web2:
    ansible_processor_vcpus: 4
```

Playbooks read another host's fact as
`{{ external_fact.web1.ansible_processor_vcpus }}`, or `external_fact[item]`
inside a loop.

Timing and scope:

- The variable is injected at run start, so the run that produces a fact
  must complete before the run that consumes it starts. Facts gathered or
  set mid-run are not visible through `external_fact`.
- Only hosts of the same project are injected, and hosts without stored
  facts are omitted. When no host has facts, `external_fact` is absent
  entirely — guard reads as in section 5.

## 3. Example: weighted load balancing from core counts

A job spreads work across a web fleet in proportion to each host's CPU
capacity. The gather playbook stores `ansible_processor_vcpus` for every
web host; the distribute playbook runs on the control node, reads those
stored facts and computes each host's share.

`inventory/web.yml`:

```yaml
all:
  children:
    web:
      hosts:
        web1:
        web2:
```

`gather-facts.yml` — any playbook that gathers facts works; this one only
refreshes them:

```yaml
- name: Refresh hardware facts
  hosts: web
  gather_facts: true
```

`distribute.yml`:

```yaml
- name: Weight work by capacity
  hosts: localhost
  connection: local
  gather_facts: false
  vars:
    units: 24
  tasks:
    - name: Collect each web host's capacity
      ansible.builtin.set_fact:
        capacity: >-
          {{ capacity | default({}) |
             combine({item: external_fact[item].ansible_processor_vcpus | default(1)}) }}
      loop: '{{ groups.web }}'

    - name: Split the work proportionally
      ansible.builtin.debug:
        msg: >-
          {{ item }} gets
          {{ (units * capacity[item] / (capacity.values() | sum)) | round(1) }}
          of {{ units }} units
      loop: '{{ groups.web }}'
```

`.strangsible.yml` declares both jobs against the same inventory; give the
gather job the earlier or more frequent schedule so fresh facts are always
available:

```yaml
playbooks:
  - name: gather
    playbook: gather-facts.yml
    inventory: inventory/web.yml
    schedule: '@daily'

  - name: distribute
    playbook: distribute.yml
    inventory: inventory/web.yml
    external_facts: true
    schedule: '@every 6h'
```

With 8 and 4 virtual CPUs, the distribute playbook splits 24 units 16/8:

```text
web1 gets 16.0 of 24 units
web2 gets 8.0 of 24 units
```

Hosts without stored facts fall back to a capacity of 1
(`| default(1)`), so the very first distribute run — before any gather run
completed — splits the work evenly instead of failing.

## 4. Example: a custom fact across hosts

`set_fact` results are captured like gathered facts, so a host can publish
custom values for other playbooks to read. Here web1 publishes the vhosts
it serves and a monitoring job consumes them.

The publish playbook, running on web1 (`gather_facts` stays on, so the
snapshot holds the gathered facts plus the custom one):

```yaml
- name: Publish the vhost list
  hosts: web1
  tasks:
    - name: Record the vhosts served by this host
      ansible.builtin.set_fact:
        vhost_names:
          - app1.example.com
          - app2.example.com
```

The consuming playbook, with `external_facts` enabled:

```yaml
- name: Point monitoring at the web vhosts
  hosts: monitor
  tasks:
    - name: Add a check per vhost
      ansible.builtin.debug:
        msg: 'monitor {{ item }} served by web1'
      loop: "{{ (external_fact | default({})).get('web1', {}).get('vhost_names', []) }}"
```

`.strangsible.yml`:

```yaml
playbooks:
  - name: publish-vhosts
    playbook: publish-vhosts.yml
    inventory: inventory/site.yml

  - name: monitor-vhosts
    playbook: monitor-vhosts.yml
    inventory: inventory/site.yml
    external_facts: true
```

The monitoring playbook sees `external_fact.web1.vhost_names` only after a
publish run completed; until then the loop is empty (the `.get(..., [])`
fallback). Custom facts live in the same snapshot as gathered facts — the
latest run that produced facts for the host wins.

## 5. Guarding against missing facts

`external_fact` is absent when no host of the project has stored facts, and
individual hosts are omitted when they have none. Two read patterns stay
safe in both cases:

- Chain the access and default the whole expression — a missing
  intermediate key collapses to the default:

  ```yaml
  { { external_fact.web1.ansible_processor_vcpus | default(1) } }
  ```

- Walk the mapping explicitly:

  ```yaml
  {{ (external_fact | default({})).get('web1', {}).get('vhost_names', []) }}
  ```

Inside loops, bracket access behaves the same way:
`{{ external_fact[item].vhost_names | default([]) }}`.

Remember that facts gathered mid-run are not in `external_fact` — it is the
snapshot taken at run start. Use the run's own gathered or `set_fact`
values for hosts playing in the same run.

## Where to go next

- [.strangsible.yml reference](./204-reference-strangsible-yml.md) — the
  `external_facts` option and all other run options.
- [Set up an Ansible project](./102-howto-project-setup.md) — register the
  project and declare its playbooks.
- [Manage secrets](./109-howto-secrets.md) — fact values are masked, but
  never put credentials in facts; store them as secrets instead.
