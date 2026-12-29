# GoMeet IPv4 STUN check. No installation, uploads, or configuration changes.
# Same UDP socket, destinations A B A B. Only equality labels leave the test.
& {
    $ErrorActionPreference = 'Stop'
    $udp = $null
    function Get-PublicEndpoint($addresses, $port) {
        foreach ($ip in $addresses) {
            $b = $ip.GetAddressBytes()
            if ($b.Length -ne 4 -or $b[0] -in 0,10,28,127 -or $b[0] -ge 224) { continue }
            if (($b[0] -eq 169 -and $b[1] -eq 254) -or ($b[0] -eq 172 -and $b[1] -in 16..31) -or
                ($b[0] -eq 192 -and $b[1] -eq 168) -or ($b[0] -eq 198 -and $b[1] -in 18,19) -or
                ($b[0] -eq 100 -and $b[1] -in 64..127)) { continue }
            return [Net.IPEndPoint]::new($ip,$port)
        }
    }
    function Get-Endpoint($name, $port) {
        try {
            $ep = Get-PublicEndpoint ([Net.Dns]::GetHostAddresses($name)) $port
            if ($ep) { return $ep }
        } catch {}
        # Some local resolvers return a virtual address even for STUN.
        $reply = Invoke-RestMethod "https://cloudflare-dns.com/dns-query?name=$name&type=A" -Headers @{Accept='application/dns-json'} -TimeoutSec 4
        $addresses = $reply.Answer | Where-Object { $_.type -eq 1 } | ForEach-Object { [Net.IPAddress]::Parse($_.data) }
        $ep = Get-PublicEndpoint $addresses $port
        if (!$ep) { throw 'DNS' }
        return $ep
    }
    function Get-Mapping($socket, $target) {
        # STUN Binding request with a fresh 96-bit transaction ID.
        [byte[]]$q = @(0,1,0,0,33,18,164,66) + [guid]::NewGuid().ToByteArray()[0..11]
        $source = [Net.IPEndPoint]::new([Net.IPAddress]::Any,0)
        try {
            [void]$socket.Send($q,$q.Length,$target)
            $r = $socket.Receive([ref]$source)
        } catch { return }
        if (!$source.Equals($target) -or $r.Length -lt 20 -or $r[0] -ne 1 -or $r[1] -ne 1) { return }
        for ($i=4; $i -lt 20; $i++) { if ($r[$i] -ne $q[$i]) { return } }
        for ($i=20; $i+4 -le $r.Length; $i+=4+(($len+3) -band -4)) {
            $len = 256*$r[$i+2]+$r[$i+3]
            if ($i+4+$len -gt $r.Length) { return }
            if ($r[$i] -eq 0 -and $r[$i+1] -eq 32 -and $len -eq 8 -and $r[$i+5] -eq 1) {
                # XOR-MAPPED-ADDRESS uses the same cookie for every IPv4 reply.
                return @{ Address=[BitConverter]::ToUInt32($r,$i+8); Port=[BitConverter]::ToUInt16($r,$i+6) }
            }
        }
    }
    function Get-Pattern($rows, $key) {
        $labels = @{}
        foreach ($row in $rows) {
            if (!$row) { '-' ; continue }
            $v = [string]$row[$key]
            if (!$labels.ContainsKey($v)) { $labels[$v] = $labels.Count+1 }
            $labels[$v]
        }
    }
    try {
        $stage = 'adapter'
        $nic = [Net.NetworkInformation.NetworkInterface]::GetAllNetworkInterfaces() |
            Where-Object { $_.OperationalStatus -eq 'Up' -and $_.NetworkInterfaceType -in 'Ethernet','Wireless80211' -and
                $_.GetIPProperties().GatewayAddresses.Count -and ($_.Name+' '+$_.Description) -notmatch 'clash|virtual|wintun|tap-windows' } |
            Select-Object -First 1
        $props = $nic.GetIPProperties()
        $v6 = 'no'
        foreach ($a in $props.UnicastAddresses) {
            if ($a.Address.AddressFamily -eq 'InterNetworkV6' -and $a.Address.GetAddressBytes()[0] -in 32..63) { $v6='yes' }
        }
        $local = $props.UnicastAddresses | Where-Object { $_.Address.AddressFamily -eq 'InterNetwork' -and $_.Address.IPAddressToString -notlike '169.254.*' } | Select-Object -First 1
        if (!$local) { throw 'No IPv4' }
        $stage = 'DNS'
        $a = Get-Endpoint 'stun.cloudflare.com' 3478
        $b = Get-Endpoint 'stun.l.google.com' 19302
        if ($a.Address.Equals($b.Address)) { throw 'Same destination' }
        $stage = 'UDP'
        $udp = [Net.Sockets.UdpClient]::new([Net.IPEndPoint]::new($local.Address,0))
        $udp.Client.ReceiveTimeout = 1500
        $rows = @()
        foreach ($target in $a,$b,$a,$b) { $rows += ,(Get-Mapping $udp $target) }
        $count = @($rows | Where-Object { $_ }).Count
        $ip = (Get-Pattern $rows 'Address') -join ''
        $ports = (Get-Pattern $rows 'Port') -join ''
        "GoMeet IPv6=$v6 UDP=$count/4 IP-pattern=$ip Port-pattern=$ports"
    } catch {
        "GoMeet check failed at $stage"
    } finally {
        if ($udp) { $udp.Close() }
    }
}
