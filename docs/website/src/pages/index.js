import React from 'react';
import Link from '@docusaurus/Link';
import Layout from '@theme/Layout';
import useBaseUrl from '@docusaurus/useBaseUrl';
import ScreenshotCarousel from '@site/src/components/ScreenshotCarousel';

export default function Home() {
  return (
    <Layout
      title="Strangsible"
      description="An Ansible control server that keeps your infrastructure in sync with your playbooks.">
      <header className="hero hero--primary heroBanner">
        <div className="container">
          <div className="heroSplit">
            <div className="heroCarousel">
              <ScreenshotCarousel />
            </div>
            <div className="heroCopy">
              <h1 className="hero__title">Strangsible</h1>
              <p className="heroSubtitle">
                An Ansible Control Server to run your Playbooks.
              </p>
              <div>
                <Link className="button button--secondary button--lg" to="/docs/">
                  Read the documentation
                </Link>
              </div>
            </div>
          </div>
        </div>
      </header>
      <main className="container" style={{padding: '2rem 0 3rem'}}>
        <div className="row">
          <div className="col col--4">
            <h3>Scheduled Playbook Runs</h3>
            <p>Run your Ansible playbooks on a schedule, ensure reality reflects your code</p>
          </div>
          <div className="col col--4">
            <h3>Change Reporting</h3>
            <p>Tracks Tasks changes, enabling you check when resources changed, and helps you troubleshooting errors.</p>
          </div>
          <div className="col col--4">
            <h3>Facts and Secrets Management</h3>
            <p>Offers helpers for Secrets rotation and Facts management, enabling further infrastructure instrumentation.</p>
          </div>
          <div className="col col--4">
            <h3>Sandboxing</h3>
            <p>Protects the Ansible control node by leveraging Linux Kernel Landlock.</p>
          </div>
          <div className="col col--4">
            <h3>Git Workflow</h3>
            <p>Syncs your Ansible projects from Git in realtime thanks to webhook integration.</p>
          </div>
          <div className="col col--4">
            <h3>SSH Deploy Key/Certificate Management</h3>
            <p>Leverages short-lived SSH certficates to avoid hardcoded keys.</p>
          </div>
        </div>
      </main>
    </Layout>
  );
}
