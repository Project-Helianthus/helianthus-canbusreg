The native members of the Growatt fault bits, selected diagnostic codes, summary
bits and retained fault bits carry `name`, the condition name the protocol page
documents for the selected dictionary. A member without a documented name has no
`name`. A summary bit with several possible conditions lists them and states that
the cause is not determined. The LINK `selected_a_index` and `selected_b_index`
members now accept an index that ends in zero, such as 20 or 130, which they read
as invalid before.
