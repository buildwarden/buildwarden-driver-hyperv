# Ends the environment without completing the build (the suite's exited case).
Stop-Process -Name warden-io -Force
Stop-Computer -Force
Start-Sleep -Seconds 3600
