import { Center, Loader, Table } from '@mantine/core'

// ResourceTable renders the standard Mantine Table header, rows, and
// loading/empty fallback cells shared across list screens.
export function ResourceTable({
  columns,
  items,
  renderRow,
  loading = false,
  empty,
  hideEmpty = false,
  prefixRows = null,
  minWidth = 520,
  emptyProps,
  ...tableProps
}) {
  const list = items || []
  const colSpan = columns.length
  const table = (
    <Table {...tableProps}>
      <Table.Thead>
        <Table.Tr>
          {columns.map((col, idx) => (
            <Table.Th key={col || idx}>{col}</Table.Th>
          ))}
        </Table.Tr>
      </Table.Thead>
      <Table.Tbody>
        {prefixRows}
        {loading ? (
          <Table.Tr>
            <Table.Td colSpan={colSpan}>
              <Center py="md">
                <Loader size="sm" />
              </Center>
            </Table.Td>
          </Table.Tr>
        ) : list.length > 0 ? (
          list.map(renderRow)
        ) : !hideEmpty && empty != null ? (
          <Table.Tr>
            <Table.Td colSpan={colSpan} {...emptyProps}>
              {empty}
            </Table.Td>
          </Table.Tr>
        ) : null}
      </Table.Tbody>
    </Table>
  )
  return minWidth ? (
    <Table.ScrollContainer minWidth={minWidth}>{table}</Table.ScrollContainer>
  ) : (
    table
  )
}
