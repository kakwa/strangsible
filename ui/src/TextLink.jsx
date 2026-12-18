import { Anchor } from '@mantine/core'
import { Link } from 'react-router-dom'

// The single navigation link used in tables and inline text. Keeping the
// component, size and weight here prevents table links from drifting apart
// (bold run ids next to small playbook names, plain links next to blue ones).
export function TextLink({ to, children, style, ...props }) {
  return (
    <Anchor
      component={Link}
      to={to}
      c="blue"
      size="sm"
      fw={400}
      underline="hover"
      style={{ cursor: 'pointer', ...style }}
      {...props}
    >
      {children}
    </Anchor>
  )
}
