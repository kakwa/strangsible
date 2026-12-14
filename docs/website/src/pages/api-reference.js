import React from 'react';
import Layout from '@theme/Layout';
import Link from '@docusaurus/Link';
import useBaseUrl from '@docusaurus/useBaseUrl';
import ApiReference from '@site/src/components/ApiReference';

// Full-screen home of the interactive HTTP API reference. The docs page
// (docs/207-reference-api.md) only carries a short summary and links here,
// because the Stoplight Elements app needs the whole viewport to render its
// sidebar layout comfortably.
export default function ApiReferencePage() {
  return (
    <Layout
      title="HTTP API reference"
      description="Interactive reference for the Strangsible HTTP API.">
      <div className="apiReferencePage">
        <div className="apiReferenceBar">
          <Link className="apiReferenceBack" to="/docs/reference-api">
            &larr; HTTP API reference docs
          </Link>
        </div>
        <ApiReference className="apiReferenceFrame" />
      </div>
    </Layout>
  );
}
