When a running CAN instance loses its interface, SemReg schedules retries under
the instance's existing retry policy and reports the attempt number and next
attempt time. The instance resumes receiving when the interface returns,
without restarting the add-on.
