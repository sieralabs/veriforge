//! Zero-copy decoding for captured packets in the traffic inspector.

pub const ETHERNET_HEADER_LEN: usize = 14;
pub const IPV4_MIN_HEADER_LEN: usize = 20;

pub struct Packet<'a> {
    bytes: &'a [u8],
}

impl<'a> Packet<'a> {
    pub fn new(bytes: &'a [u8]) -> Self {
        Self { bytes }
    }

    /// Returns the IPv4 payload described by the outer header.
    pub fn ipv4_payload(&self) -> Option<&'a [u8]> {
        let header = self
            .bytes
            .get(ETHERNET_HEADER_LEN..ETHERNET_HEADER_LEN + IPV4_MIN_HEADER_LEN)?;
        let ihl = (header[0] & 0x0f) as usize * 4;
        if ihl < IPV4_MIN_HEADER_LEN {
            return None;
        }
        let total_len = u16::from_be_bytes([header[2], header[3]]) as usize;
        if total_len < ihl {
            return None;
        }
        let payload_len = total_len - ihl;
        let offset = ETHERNET_HEADER_LEN + ihl;
        if offset > self.bytes.len() {
            return None;
        }
        Some(unsafe { std::slice::from_raw_parts(self.bytes.as_ptr().add(offset), payload_len) })
    }
}
