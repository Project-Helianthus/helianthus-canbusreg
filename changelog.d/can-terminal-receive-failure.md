The CAN driver now signals terminal receive errors to SemReg. The host withdraws
the affected generation and reports nonretryable `PROVIDER_UNAVAILABLE`. Normal
cancellation and shutdown leave the failure signal open.
