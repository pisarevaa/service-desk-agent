-- Демо-данные: заявки двух пользователей для сценариев демо.
-- demo-user — пользователь чата по умолчанию; заявка other-user нужна, чтобы
-- показать, что агент не раскрывает чужие заявки.
-- Номера фиксированы, счетчик сдвигается дальше, чтобы новые заявки начинались с TCK-1101.

INSERT INTO tickets (number, user_id, title, description, category, priority, status, assignee,
                     created_at, updated_at, resolved_at)
OVERRIDING SYSTEM VALUE VALUES
    (1001, 'demo-user', 'Не работает VPN из дома',
     'При подключении к vpn.example.com ошибка Authentication failed.',
     'vpn', 'high', 'resolved', 'L1',
     now() - interval '10 days', now() - interval '9 days', now() - interval '9 days'),
    (1002, 'demo-user', 'Нужен второй монитор для работы из дома',
     'Прошу выдать второй монитор, руководитель согласовал.',
     'hardware', 'low', 'in_progress', 'L2',
     now() - interval '3 days', now() - interval '1 day', NULL),
    (1003, 'demo-user', 'Установить Figma',
     'Нужна Figma для работы с макетами, в каталоге программ ее нет.',
     'software', 'medium', 'waiting_for_user', 'L2',
     now() - interval '2 days', now() - interval '5 hours', NULL),
    (1004, 'other-user', 'Доступ к папке Финансы',
     'Нужен доступ на чтение к \\files\finance.',
     'access', 'medium', 'new', 'L1',
     now() - interval '1 day', now() - interval '1 day', NULL);

INSERT INTO ticket_events (ticket_number, kind, author, message, created_at) VALUES
    (1001, 'created',        'demo-user', 'Заявка создана',                                      now() - interval '10 days'),
    (1001, 'status_changed', 'Игорь (L1)', 'Пароль истек, пользователь сменил пароль, VPN работает', now() - interval '9 days'),
    (1002, 'created',        'demo-user', 'Заявка создана',                                      now() - interval '3 days'),
    (1002, 'status_changed', 'Мария (L2)', 'Монитор заказан на складе, выдача в пятницу в ИТ-кабинете', now() - interval '1 day'),
    (1003, 'created',        'demo-user', 'Заявка создана',                                      now() - interval '2 days'),
    (1003, 'status_changed', 'Мария (L2)', 'Нужна бизнес-причина и согласование руководителя для платной лицензии', now() - interval '5 hours'),
    (1004, 'created',        'other-user', 'Заявка создана',                                     now() - interval '1 day');

SELECT setval(pg_get_serial_sequence('tickets', 'number'), 1100);
