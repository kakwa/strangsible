import React, {useState, useCallback} from 'react';
import useBaseUrl from '@docusaurus/useBaseUrl';

const slideData = [
  {src: '/img/strangsible_logo.svg', alt: 'Strangsible logo', caption: 'An Ansible Control Server to run your Playbooks'},
  {src: '/img/screenshots/00-login.png', alt: 'Login screen', caption: 'Sign in with local or OIDC authentication'},
  {src: '/img/screenshots/01-dashboard.png', alt: 'Dashboard', caption: 'Dashboard with project status at a glance'},
  {src: '/img/screenshots/02-playbooks.png', alt: 'Playbooks', caption: 'Playbooks, schedules, and run history'},
  {src: '/img/screenshots/03-hosts.png', alt: 'Hosts', caption: 'Host inventory discovered from playbook runs'},
  {src: '/img/screenshots/04-host-detail.png', alt: 'Host detail', caption: 'Host details and per-host run history'},
  {src: '/img/screenshots/05-run-detail.png', alt: 'Run detail', caption: 'Run results with per-task output and diffs'},
];

export default function ScreenshotCarousel() {
  const [index, setIndex] = useState(0);
  const [modalOpen, setModalOpen] = useState(false);
  const count = slideData.length;

  const go = useCallback((n) => setIndex(((n % count) + count) % count), [count]);
  const next = useCallback(() => go(index + 1), [go, index]);
  const prev = useCallback(() => go(index - 1), [go, index]);

  // Resolve URLs with static hook calls (fixed slide count).
  const slides = [
    {...slideData[0], url: useBaseUrl(slideData[0].src)},
    {...slideData[1], url: useBaseUrl(slideData[1].src)},
    {...slideData[2], url: useBaseUrl(slideData[2].src)},
    {...slideData[3], url: useBaseUrl(slideData[3].src)},
    {...slideData[4], url: useBaseUrl(slideData[4].src)},
    {...slideData[5], url: useBaseUrl(slideData[5].src)},
    {...slideData[6], url: useBaseUrl(slideData[6].src)},
  ];
  const current = slides[index];

  return (
    <div
      className="screenshot-carousel"
      aria-roledescription="carousel"
      aria-label="Strangsible screenshots">
      <div className="screenshot-carousel-frame">
        <button
          type="button"
          className="screenshot-carousel-nav screenshot-carousel-nav--prev"
          onClick={prev}
          aria-label="Previous screenshot">
          &#8249;
        </button>
        <figure className="screenshot-carousel-slide">
          <img
            src={current.url}
            alt={current.alt}
            className="screenshot-carousel-image"
            loading="lazy"
            onClick={() => setModalOpen(true)}
            style={{cursor: 'pointer'}}
            title="Click to view fullscreen"
          />
        </figure>
        <button
          type="button"
          className="screenshot-carousel-nav screenshot-carousel-nav--next"
          onClick={next}
          aria-label="Next screenshot">
          &#8250;
        </button>
      </div>
      <div className="screenshot-carousel-dots" role="tablist" aria-label="Screenshot selector">
        {slides.map((s, i) => (
          <button
            key={s.src}
            type="button"
            role="tab"
            aria-selected={i === index}
            aria-label={`Show ${s.alt}`}
            className={`screenshot-carousel-dot${i === index ? ' is-active' : ''}`}
            onClick={() => go(i)}
          />
        ))}
      </div>

      {modalOpen && (
        <div className="screenshot-modal-backdrop" onClick={() => setModalOpen(false)}>
          <div className="screenshot-modal-content" onClick={(e) => e.stopPropagation()}>
            <button
              type="button"
              className="screenshot-modal-close"
              onClick={() => setModalOpen(false)}
              aria-label="Close modal">
              &times;
            </button>
            <img
              src={current.url}
              alt={current.alt}
              className="screenshot-modal-image"
            />
          </div>
        </div>
      )}
    </div>
  );
}
