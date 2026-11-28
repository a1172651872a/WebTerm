import { queryList } from './listQuery.js'

let items = []
self.onmessage = ({ data }) => {
  if (data.items) items = data.items
  try {
    self.postMessage({ id: data.id, result: queryList(items, data.options) })
  } catch (error) {
    self.postMessage({ id: data.id, error: error.message })
  }
}
