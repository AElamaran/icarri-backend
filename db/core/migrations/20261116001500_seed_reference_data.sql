-- core database · reference data every environment needs

-- =============================================================================
-- Seed reference data
-- =============================================================================

INSERT INTO ref.vehicle_types (code, name_en, name_si, name_ta, default_capacity, max_capacity, seat_selection, sort_order) VALUES
    ('BIKE',          'Bike',          'බයිසිකලය',      'பைக்',          1,  1, false, 1),
    ('THREE_WHEELER', '3-Wheeler',     'ත්‍රිරෝද රථය',  'முச்சக்கர வண்டி', 3,  3, false, 2),
    ('CAR',           'Car',           'මෝටර් රථය',     'கார்',          4,  6, false, 3),
    ('VAN',           'Van',           'වෑන් රථය',      'வேன்',          14, 18, true,  4),
    ('BUS',           'Bus',           'බස් රථය',       'பேருந்து',      45, 60, true,  5);

INSERT INTO ref.document_types (code, applies_to, name_en, requires_number, requires_expiry, required_for_approval) VALUES
    ('NIC',                  'DRIVER',  'National Identity Card', true,  false, true),
    ('DRIVING_LICENCE',      'DRIVER',  'Driving licence',        true,  true,  true),
    ('VEHICLE_REGISTRATION', 'VEHICLE', 'Vehicle registration',   true,  false, true),
    ('REVENUE_LICENCE',      'VEHICLE', 'Revenue licence',        true,  true,  true),
    ('INSURANCE',            'VEHICLE', 'Insurance certificate',  true,  true,  true);

INSERT INTO identity.roles (code, name, is_staff, description) VALUES
    ('CUSTOMER',    'Customer',        false, 'Books seats, requests rides, pays'),
    ('DRIVER',      'Driver / Owner',  false, 'Posts availability, accepts requests, earns'),
    ('PARTNER',     'Voucher partner', false, 'Phase 3: uploads voucher stock'),
    ('SUPPORT',     'Support agent',   true,  'Handles SOS, chats and customer issues'),
    ('FINANCE',     'Finance',         true,  'Approves payouts, reconciliation'),
    ('ADMIN',       'Admin',           true,  'KYC review, user management'),
    ('SUPER_ADMIN', 'Super admin',     true,  'Role management, reference data');

INSERT INTO identity.permissions (code, description) VALUES
    ('trip.search',         'Search and view trips'),
    ('booking.create',      'Book seats'),
    ('ride_request.create', 'Request an on-demand ride'),
    ('trip.post',           'Post availability as a driver'),
    ('ride_request.respond','Accept or reject ride requests'),
    ('driver.go_online',    'Go online to receive requests'),
    ('earnings.view_own',   'View own earnings and payouts'),
    ('kyc.review',          'Approve or reject KYC documents'),
    ('user.suspend',        'Suspend a user or driver'),
    ('sos.handle',          'Acknowledge and resolve SOS alerts'),
    ('audit.view',          'Read audit and change logs'),
    ('payout.approve',      'Approve driver payouts'),
    ('role.grant',          'Grant or revoke roles');

INSERT INTO identity.role_permissions (role_code, permission_code) VALUES
    ('CUSTOMER', 'trip.search'), ('CUSTOMER', 'booking.create'), ('CUSTOMER', 'ride_request.create'),
    ('DRIVER', 'trip.search'), ('DRIVER', 'trip.post'), ('DRIVER', 'ride_request.respond'),
    ('DRIVER', 'driver.go_online'), ('DRIVER', 'earnings.view_own'),
    ('SUPPORT', 'sos.handle'),
    ('FINANCE', 'payout.approve'), ('FINANCE', 'audit.view'),
    ('ADMIN', 'kyc.review'), ('ADMIN', 'user.suspend'), ('ADMIN', 'sos.handle'), ('ADMIN', 'audit.view'),
    ('SUPER_ADMIN', 'kyc.review'), ('SUPER_ADMIN', 'user.suspend'), ('SUPER_ADMIN', 'role.grant'), ('SUPER_ADMIN', 'audit.view');
