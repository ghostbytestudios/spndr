use std::sync::{Condvar, Mutex};

pub struct Slots {
    taken: Mutex<Vec<bool>>,
    free: Condvar,
}

pub struct Slot<'a> {
    slots: &'a Slots,
    pub index: usize,
}

impl Slots {
    pub fn new(count: usize) -> Slots {
        Slots {
            taken: Mutex::new(vec![false; count.max(1)]),
            free: Condvar::new(),
        }
    }

    pub fn wait(&self) -> Slot<'_> {
        let mut taken = self.taken.lock().unwrap_or_else(|e| e.into_inner());
        loop {
            if let Some(index) = taken.iter().position(|used| !used) {
                taken[index] = true;
                return Slot { slots: self, index };
            }
            taken = self.free.wait(taken).unwrap_or_else(|e| e.into_inner());
        }
    }
}

impl Drop for Slot<'_> {
    fn drop(&mut self) {
        let mut taken = self.slots.taken.lock().unwrap_or_else(|e| e.into_inner());
        taken[self.index] = false;
        self.slots.free.notify_one();
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::time::Duration;

    #[test]
    fn a_slot_is_free_again_after_its_use() {
        let slots = Slots::new(1);
        let first = slots.wait();
        assert_eq!(first.index, 0);
        std::thread::scope(|scope| {
            let second = scope.spawn(|| slots.wait().index);
            std::thread::sleep(Duration::from_millis(50));
            assert!(!second.is_finished());
            drop(first);
            assert_eq!(second.join().unwrap(), 0);
        });
    }
}
