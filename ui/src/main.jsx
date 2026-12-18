import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { MantineProvider, createTheme } from '@mantine/core'
import '@mantine/core/styles.css'
import { BrowserRouter } from 'react-router-dom'
import App from './App.jsx'
import './index.css'

const theme = createTheme({
  primaryShade: { light: 8, dark: 6 },
  fontFamily: 'system-ui, -apple-system, "Segoe UI", Roboto, sans-serif',
  // Respect the OS-level reduced-motion preference so animated components
  // (e.g. accordion panels) render instantly for users who opt out of motion.
  respectReducedMotion: true,
  components: {
    // Mantine paints cards and default inputs with the same surface color
    // (white in light mode), so form fields disappear into the card around
    // them. Tag cards with a stable class instead of tinting their surface,
    // and give the inputs inside them a slightly recessed background (see
    // index.css).
    Card: {
      classNames: { root: 'app-card' },
    },
  },
})

createRoot(document.getElementById('root')).render(
  <StrictMode>
    <BrowserRouter>
      <MantineProvider theme={theme} defaultColorScheme="auto">
        <App />
      </MantineProvider>
    </BrowserRouter>
  </StrictMode>,
)
